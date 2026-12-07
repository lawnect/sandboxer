package guestagent

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"time"
)

// 로드 대기에 쓰려고 탭마다 기억해 두는 수명 주기 이벤트의 수.
const lifecycleHistory = 512

// 탭이 앞에 보이는지 확인하는 시간.
const visibilityTimeout = 3 * time.Second

// tabRegistry는 탭(Target)마다 DevTools 세션을 하나씩 쥐는 표다. 세션은 필요할 때 붙이고 탭이 사라지면 버린다.
type tabRegistry struct {
	cdp *cdpConn

	mu        sync.Mutex
	byTarget  map[string]*tabSession
	bySession map[string]*tabSession
	attaching map[string]chan struct{}
}

type lifecycleEvent struct {
	seq      int64
	frameID  string
	loaderID string
	name     string
}

type tabSession struct {
	targetID  string
	sessionID string
	cdpDone   <-chan struct{}

	mu     sync.Mutex
	seq    int64
	events []lifecycleEvent
	wake   chan struct{}
	gone   bool
}

func newTabRegistry(cdp *cdpConn) *tabRegistry {
	t := &tabRegistry{
		cdp:       cdp,
		byTarget:  map[string]*tabSession{},
		bySession: map[string]*tabSession{},
		attaching: map[string]chan struct{}{},
	}
	cdp.setEventHandler(t.onEvent)
	return t
}

func (t *tabRegistry) onEvent(sessionID, method string, params json.RawMessage) {
	switch method {
	case "Page.lifecycleEvent":
		t.mu.Lock()
		ts := t.bySession[sessionID]
		t.mu.Unlock()
		if ts == nil {
			return
		}
		var p struct {
			FrameID  string `json:"frameId"`
			LoaderID string `json:"loaderId"`
			Name     string `json:"name"`
		}
		if json.Unmarshal(params, &p) == nil {
			ts.record(lifecycleEvent{frameID: p.FrameID, loaderID: p.LoaderID, name: p.Name})
		}
	case "Target.detachedFromTarget":
		var p struct {
			SessionID string `json:"sessionId"`
		}
		if json.Unmarshal(params, &p) == nil {
			t.drop(p.SessionID)
		}
	}
}

func (ts *tabSession) record(e lifecycleEvent) {
	ts.mu.Lock()
	ts.seq++
	e.seq = ts.seq
	ts.events = append(ts.events, e)
	if len(ts.events) > lifecycleHistory {
		ts.events = ts.events[len(ts.events)-lifecycleHistory:]
	}
	old := ts.wake
	ts.wake = make(chan struct{})
	ts.mu.Unlock()
	if old != nil {
		close(old)
	}
}

// mark는 지금까지 본 이벤트의 번호를 돌려준다. 이 번호 뒤에 온 이벤트만 기다릴 때 쓴다.
func (ts *tabSession) mark() int64 {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	return ts.seq
}

// waitFor는 after 이후에 name 이벤트가 오길 기다린다. loaderID가 있으면 그 문서의 이벤트만 센다.
// frameID가 비어 있지 않으면 그 프레임(주 프레임)의 이벤트만 센다.
func (ts *tabSession) waitFor(ctx context.Context, after int64, name, frameID, loaderID string) error {
	for {
		ts.mu.Lock()
		for _, e := range ts.events {
			if e.seq > after && e.name == name && (frameID == "" || e.frameID == frameID) && (loaderID == "" || e.loaderID == loaderID) {
				ts.mu.Unlock()
				return nil
			}
		}
		if ts.gone {
			ts.mu.Unlock()
			return rpcErr(CodeNotFound, "the tab was closed")
		}
		if ts.wake == nil {
			ts.wake = make(chan struct{})
		}
		wake := ts.wake
		ts.mu.Unlock()
		select {
		case <-wake:
		case <-ts.cdpDone:
			return rpcErr(CodeBrowserDown, "browser is not running")
		case <-ctx.Done():
			return context.Cause(ctx)
		}
	}
}

// drop은 사라진 세션을 표에서 지운다.
func (t *tabRegistry) drop(sessionID string) {
	t.mu.Lock()
	ts := t.bySession[sessionID]
	if ts != nil {
		delete(t.bySession, sessionID)
		delete(t.byTarget, ts.targetID)
	}
	t.mu.Unlock()
	if ts != nil {
		ts.mu.Lock()
		ts.gone = true
		old := ts.wake
		ts.wake = nil
		ts.mu.Unlock()
		if old != nil {
			close(old)
		}
	}
}

// session은 탭의 DevTools 세션을 돌려준다. 없으면 붙이고 수명 주기 이벤트를 켠다.
// 같은 탭에 대한 동시 attach 요청은 한 번만 수행하고 초기화가 끝난 뒤 공유한다.
func (t *tabRegistry) session(ctx context.Context, targetID string) (*tabSession, error) {
	for {
		t.mu.Lock()
		if ts := t.byTarget[targetID]; ts != nil {
			t.mu.Unlock()
			return ts, nil
		}
		if wait := t.attaching[targetID]; wait != nil {
			t.mu.Unlock()
			select {
			case <-wait:
				continue
			case <-t.cdp.done:
				return nil, rpcErr(CodeBrowserDown, "browser is not running")
			case <-ctx.Done():
				return nil, context.Cause(ctx)
			}
		}
		wait := make(chan struct{})
		t.attaching[targetID] = wait
		t.mu.Unlock()

		ts, err := t.attach(ctx, targetID)
		t.mu.Lock()
		delete(t.attaching, targetID)
		if err == nil {
			t.byTarget[targetID] = ts
		}
		close(wait)
		t.mu.Unlock()
		return ts, err
	}
}

func (t *tabRegistry) attach(ctx context.Context, targetID string) (*tabSession, error) {
	var attached struct {
		SessionID string `json:"sessionId"`
	}
	err := t.cdp.callInto(ctx, "", "Target.attachToTarget", map[string]any{"targetId": targetID, "flatten": true}, &attached)
	if err != nil {
		return nil, mapCDPError(err)
	}
	ts := &tabSession{targetID: targetID, sessionID: attached.SessionID, cdpDone: t.cdp.done, wake: make(chan struct{})}
	t.mu.Lock()
	t.bySession[ts.sessionID] = ts
	t.mu.Unlock()
	for _, step := range []struct {
		method string
		params any
	}{{"Page.enable", nil}, {"Page.setLifecycleEventsEnabled", map[string]any{"enabled": true}}} {
		if _, err := t.cdp.call(ctx, ts.sessionID, step.method, step.params); err != nil {
			t.drop(ts.sessionID)
			dctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
			_, _ = t.cdp.call(dctx, "", "Target.detachFromTarget", map[string]any{"sessionId": ts.sessionID})
			cancel()
			return nil, mapCDPError(err)
		}
	}
	return ts, nil
}

// callTab은 탭 세션에서 허용 목록의 메서드를 부른다. 세션이 사라졌으면 표에서 지운다.
func (t *tabRegistry) callTab(ctx context.Context, ts *tabSession, method string, params any, out any) error {
	err := t.cdp.callInto(ctx, ts.sessionID, method, params, out)
	if err != nil {
		var ce *CDPError
		if errors.As(err, &ce) && ce.Code == -32001 {
			t.drop(ts.sessionID)
		}
		return mapCDPError(err)
	}
	return nil
}

// mapCDPError는 Chromium의 오류를 응답 오류로 바꾼다.
func mapCDPError(err error) error {
	var rpc *RPCError
	if errors.As(err, &rpc) {
		return rpc
	}
	var denied *ErrCDPNotAllowed
	if errors.As(err, &denied) {
		return rpcErr(CodeNotAllowed, "%s", denied.Error())
	}
	var ce *CDPError
	if errors.As(err, &ce) {
		msg := strings.TrimSpace(ce.Message)
		switch {
		case strings.Contains(msg, "Could not find node") || strings.Contains(msg, "No node with given id") || strings.Contains(msg, "No node found for given backend id") || strings.Contains(msg, "Node with given id does not belong"):
			return rpcErr(CodeStaleRef, "the element is gone; read the page again for fresh refs")
		case strings.Contains(msg, "Node does not have a layout object") || strings.Contains(msg, "Could not compute box model") || strings.Contains(msg, "Could not compute content quads"):
			return rpcErr(CodeNotVisible, "the element has no visible box")
		case strings.Contains(msg, "No target with given id") || strings.Contains(msg, "Session with given id not found") || strings.Contains(msg, "Target closed") || strings.Contains(msg, "No session with given id"):
			return rpcErr(CodeNotFound, "no such tab")
		}
		return rpcErr(CodeBrowserError, "%s: %s", ce.Method, msg)
	}
	return err
}
