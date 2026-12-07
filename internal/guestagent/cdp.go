package guestagent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
)

// DevTools 파이프의 메시지는 NUL(0x00)로 끝나는 JSON이다. 한 메시지의 상한.
const maxCDPMessage = 128 << 20

// 이 파일이 데몬 안에서 Chromium과 말하는 유일한 길이다. 호스트는 CDP를 직접 보내지 못하고,
// 데몬의 고수준 동작이 아래 허용 목록의 메서드만 부른다. 목록 밖 메서드는 파이프에 쓰기 전에 거절한다.

// 쿠키·저장소·임의 스크립트 실행으로 이어지는 도메인은 허용 목록에 없다(기본 거절). 목록에 올리는 메서드는
// 하나씩 이유가 있어야 한다.
var cdpAllowed = map[string]func(params map[string]any) error{
	"Browser.getVersion": nil,

	"Target.getTargets":       nil,
	"Target.createTarget":     checkCreateTarget,
	"Target.closeTarget":      nil,
	"Target.activateTarget":   nil,
	"Target.attachToTarget":   checkFlatAttach,
	"Target.detachFromTarget": nil,

	"Page.enable":                    nil,
	"Page.setLifecycleEventsEnabled": nil,
	"Page.navigate":                  checkNavigate,
	"Page.reload":                    nil,
	"Page.getNavigationHistory":      nil,
	"Page.navigateToHistoryEntry":    nil,
	"Page.getFrameTree":              nil,
	"Page.captureScreenshot":         nil,
	"Page.getLayoutMetrics":          nil,

	"DOM.getContentQuads":        nil,
	"DOM.scrollIntoViewIfNeeded": nil,
	"DOM.focus":                  nil,

	"Accessibility.getFullAXTree": nil,

	"Input.dispatchMouseEvent": nil,
	"Input.dispatchKeyEvent":   nil,
	"Input.insertText":         nil,

	// 고정 스크립트 하나만 허용한다(탭이 앞에 보이는지 읽기). 그 밖의 식은 거절한다.
	"Runtime.evaluate": checkFixedScript,
}

// 탭이 앞에 보이는지 읽는 고정 스크립트. 값을 읽기만 하고 아무것도 바꾸지 않는다.
const visibilityScript = "document.visibilityState"

func checkFixedScript(p map[string]any) error {
	expr, _ := p["expression"].(string)
	if expr != visibilityScript {
		return errors.New("only the fixed visibility script may be evaluated")
	}
	for k := range p {
		switch k {
		case "expression", "returnByValue":
		default:
			return fmt.Errorf("parameter %q is not allowed with the fixed script", k)
		}
	}
	return nil
}

func checkCreateTarget(p map[string]any) error {
	for k := range p {
		switch k {
		case "url", "newWindow", "background":
		default:
			return fmt.Errorf("parameter %q is not allowed", k)
		}
	}
	if raw, exists := p["url"]; exists {
		u, ok := raw.(string)
		if !ok {
			return errors.New("url must be a string")
		}
		return checkURL(u)
	}
	return nil
}

func checkNavigate(p map[string]any) error {
	u, _ := p["url"].(string)
	if err := checkURL(u); err != nil {
		return err
	}
	for k := range p {
		switch k {
		case "url", "transitionType":
		default:
			return fmt.Errorf("parameter %q is not allowed", k)
		}
	}
	return nil
}

func checkFlatAttach(p map[string]any) error {
	if flat, _ := p["flatten"].(bool); !flat {
		return errors.New("only flattened sessions are allowed")
	}
	return nil
}

// ErrCDPNotAllowed는 허용 목록 밖의 메서드다.
type ErrCDPNotAllowed struct{ Method string }

func (e *ErrCDPNotAllowed) Error() string {
	return "DevTools method " + e.Method + " is not on the allowlist"
}

// checkAllowed는 메서드와 매개변수를 허용 목록에 대어 본다.
func checkAllowed(method string, params any) error {
	check, ok := cdpAllowed[method]
	if !ok {
		return &ErrCDPNotAllowed{Method: method}
	}
	if check == nil {
		return nil
	}
	var m map[string]any
	if params != nil {
		raw, err := json.Marshal(params)
		if err != nil {
			return err
		}
		if err := json.Unmarshal(raw, &m); err != nil {
			return err
		}
	}
	if err := check(m); err != nil {
		var rpc *RPCError
		if errors.As(err, &rpc) {
			return rpc
		}
		return &RPCError{Code: CodeNotAllowed, Message: method + ": " + err.Error()}
	}
	return nil
}

type cdpMessage struct {
	ID        int64           `json:"id,omitempty"`
	Method    string          `json:"method,omitempty"`
	Params    json.RawMessage `json:"params,omitempty"`
	SessionID string          `json:"sessionId,omitempty"`
	Result    json.RawMessage `json:"result,omitempty"`
	Error     *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error,omitempty"`
}

type cdpReply struct {
	result json.RawMessage
	err    error
}

// CDPError는 Chromium이 돌려준 오류다.
type CDPError struct {
	Method  string
	Code    int
	Message string
}

func (e *CDPError) Error() string {
	return fmt.Sprintf("%s: %s (code %d)", e.Method, e.Message, e.Code)
}

// cdpConn은 DevTools 파이프 하나다. 쓰기와 읽기를 모두 데몬이 쥔다.
type cdpConn struct {
	r   io.ReadCloser
	w   io.WriteCloser
	log *Logger

	wmu sync.Mutex

	mu      sync.Mutex
	nextID  int64
	pending map[int64]chan cdpReply
	closed  bool
	onEvent func(sessionID, method string, params json.RawMessage)
	done    chan struct{}
}

func newCDPConn(r io.ReadCloser, w io.WriteCloser, log *Logger) *cdpConn {
	c := &cdpConn{r: r, w: w, log: log, pending: map[int64]chan cdpReply{}, done: make(chan struct{})}
	go c.readLoop()
	return c
}

// setEventHandler는 이벤트를 받을 함수를 정한다. 읽기 고루틴에서 불리므로 오래 막으면 안 된다.
func (c *cdpConn) setEventHandler(f func(sessionID, method string, params json.RawMessage)) {
	c.mu.Lock()
	c.onEvent = f
	c.mu.Unlock()
}

func (c *cdpConn) readLoop() {
	defer c.close()
	var acc []byte
	buf := make([]byte, 256<<10)
	for {
		n, err := c.r.Read(buf)
		acc = append(acc, buf[:n]...)
		for {
			i := bytes.IndexByte(acc, 0)
			if i < 0 {
				break
			}
			msg := acc[:i]
			acc = acc[i+1:]
			if len(msg) > 0 {
				c.dispatch(msg)
			}
		}
		// 큰 응답(스크린샷 등)을 처리한 뒤 빈 슬라이스나 큰 앞부분이 뒷배열을 붙잡지 않도록 줄인다.
		if len(acc) == 0 {
			acc = nil
		} else if cap(acc) > 1<<20 && cap(acc) > len(acc)*2 {
			acc = append([]byte(nil), acc...)
		}
		if len(acc) > maxCDPMessage {
			c.log.Errorf("DevTools message over %d bytes; closing the pipe", maxCDPMessage)
			return
		}
		if err != nil {
			return
		}
	}
}

func (c *cdpConn) dispatch(raw []byte) {
	var m cdpMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		c.log.Warnf("DevTools sent a message that is not valid JSON: %v", err)
		return
	}
	if m.ID != 0 {
		c.mu.Lock()
		ch := c.pending[m.ID]
		delete(c.pending, m.ID)
		c.mu.Unlock()
		if ch == nil {
			return
		}
		if m.Error != nil {
			ch <- cdpReply{err: &CDPError{Code: m.Error.Code, Message: m.Error.Message}}
		} else {
			ch <- cdpReply{result: m.Result}
		}
		return
	}
	c.mu.Lock()
	handler := c.onEvent
	c.mu.Unlock()
	if handler != nil && m.Method != "" {
		handler(m.SessionID, m.Method, m.Params)
	}
}

// fail은 기다리는 호출을 모두 오류로 끝낸다.
func (c *cdpConn) fail(err error) {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.closed = true
	pending := c.pending
	c.pending = map[int64]chan cdpReply{}
	close(c.done)
	c.mu.Unlock()
	for _, ch := range pending {
		ch <- cdpReply{err: err}
	}
}

func (c *cdpConn) close() {
	c.fail(errors.New("DevTools pipe closed"))
	_ = c.w.Close()
	_ = c.r.Close()
}

// call은 허용 목록을 통과한 메서드만 파이프에 쓴다. sessionID가 비면 브라우저 수준 호출이다.
func (c *cdpConn) call(ctx context.Context, sessionID, method string, params any) (json.RawMessage, error) {
	if err := checkAllowed(method, params); err != nil {
		c.log.Warnf("DevTools call refused: %v", err)
		return nil, err
	}
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil, rpcErr(CodeBrowserDown, "browser is not running")
	}
	c.nextID++
	id := c.nextID
	ch := make(chan cdpReply, 1)
	c.pending[id] = ch
	c.mu.Unlock()

	msg := map[string]any{"id": id, "method": method}
	if params != nil {
		msg["params"] = params
	}
	if sessionID != "" {
		msg["sessionId"] = sessionID
	}
	payload, err := json.Marshal(msg)
	if err != nil {
		c.forget(id)
		return nil, err
	}
	payload = append(payload, 0)
	c.wmu.Lock()
	_, err = c.w.Write(payload)
	c.wmu.Unlock()
	if err != nil {
		c.forget(id)
		return nil, rpcErr(CodeBrowserDown, "browser pipe write failed: %v", err)
	}
	select {
	case reply := <-ch:
		if reply.err != nil {
			var ce *CDPError
			if errors.As(reply.err, &ce) {
				ce.Method = method
			}
			return nil, reply.err
		}
		return reply.result, nil
	case <-ctx.Done():
		c.forget(id)
		return nil, context.Cause(ctx)
	case <-c.done:
		c.forget(id)
		return nil, rpcErr(CodeBrowserDown, "browser is not running")
	}
}

func (c *cdpConn) forget(id int64) {
	c.mu.Lock()
	delete(c.pending, id)
	c.mu.Unlock()
}

// callInto는 call의 결과를 구조체로 읽는다.
func (c *cdpConn) callInto(ctx context.Context, sessionID, method string, params any, out any) error {
	raw, err := c.call(ctx, sessionID, method, params)
	if err != nil {
		return err
	}
	if out == nil || len(raw) == 0 {
		return nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("%s: unexpected reply: %w", method, err)
	}
	return nil
}
