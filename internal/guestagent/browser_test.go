package guestagent

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeChromium은 DevTools 파이프의 맞은편 끝이다. 받은 메서드를 모두 기록하고 필요한 답을 돌려준다.
type fakeChromium struct {
	t    *testing.T
	in   *io.PipeReader // 데몬이 쓴 것
	out  *io.PipeWriter // 데몬이 읽는 것
	mu   sync.Mutex
	log  []fakeCall
	tabs []*fakeTab
	// 시험에서 바꾸는 값
	ax          string
	noLoadEvent bool
	visible     string // 앞에 보이는 탭 id
	missingNode int64
	seq         int
	// 닫기 요청 뒤 탭이 목록에서 사라지기까지의 지연. stubborn이면 닫기 전 확인 창처럼 끝내 닫히지 않는다.
	closeDelay time.Duration
	stubborn   bool
}

type fakeTab struct{ id, url, title string }

type fakeCall struct {
	method    string
	sessionID string
	params    map[string]any
}

func (f *fakeChromium) calls(method string) []fakeCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []fakeCall
	for _, c := range f.log {
		if c.method == method {
			out = append(out, c)
		}
	}
	return out
}

func (f *fakeChromium) emit(sessionID, method string, params any) {
	b, _ := json.Marshal(map[string]any{"method": method, "params": params, "sessionId": sessionID})
	f.out.Write(append(b, 0))
}

func (f *fakeChromium) serve() {
	var acc []byte
	buf := make([]byte, 64<<10)
	for {
		n, err := f.in.Read(buf)
		acc = append(acc, buf[:n]...)
		for {
			i := bytes.IndexByte(acc, 0)
			if i < 0 {
				break
			}
			var m struct {
				ID        int64          `json:"id"`
				Method    string         `json:"method"`
				Params    map[string]any `json:"params"`
				SessionID string         `json:"sessionId"`
			}
			if json.Unmarshal(acc[:i], &m) != nil {
				f.t.Errorf("daemon wrote invalid JSON to the DevTools pipe")
			}
			acc = acc[i+1:]
			f.mu.Lock()
			f.log = append(f.log, fakeCall{m.Method, m.SessionID, m.Params})
			f.mu.Unlock()
			f.reply(m.ID, m.Method, m.SessionID, m.Params)
		}
		if err != nil {
			return
		}
	}
}

func (f *fakeChromium) tab(id string) *fakeTab {
	for _, t := range f.tabs {
		if t.id == id {
			return t
		}
	}
	return nil
}

func (f *fakeChromium) tabOfSession(session string) *fakeTab {
	return f.tab(strings.TrimPrefix(session, "S-"))
}

func png(w, h uint32) []byte {
	b := []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR")
	b = binary.BigEndian.AppendUint32(b, w)
	b = binary.BigEndian.AppendUint32(b, h)
	return append(b, bytes.Repeat([]byte{7}, 200)...)
}

func (f *fakeChromium) reply(id int64, method, session string, p map[string]any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	respond := func(result any) {
		b, _ := json.Marshal(map[string]any{"id": id, "result": result})
		f.out.Write(append(b, 0))
	}
	fail := func(code int, msg string) {
		b, _ := json.Marshal(map[string]any{"id": id, "error": map[string]any{"code": code, "message": msg}})
		f.out.Write(append(b, 0))
	}
	switch method {
	case "Browser.getVersion":
		respond(map[string]any{"product": "Fake/1"})
	case "Target.getTargets":
		var infos []map[string]any
		for _, t := range f.tabs {
			infos = append(infos, map[string]any{"targetId": t.id, "type": "page", "title": t.title, "url": t.url})
		}
		infos = append(infos, map[string]any{"targetId": "SW", "type": "service_worker", "title": "", "url": "x"})
		respond(map[string]any{"targetInfos": infos})
	case "Target.attachToTarget":
		id := p["targetId"].(string)
		if f.tab(id) == nil {
			fail(-32602, "No target with given id found")
			return
		}
		respond(map[string]any{"sessionId": "S-" + id})
	case "Target.createTarget":
		f.seq++
		t := &fakeTab{id: "T" + string(rune('A'+f.seq)), url: p["url"].(string)}
		f.tabs = append([]*fakeTab{t}, f.tabs...)
		f.visible = t.id
		respond(map[string]any{"targetId": t.id})
	case "Target.closeTarget":
		id := p["targetId"]
		remove := func() {
			for i, t := range f.tabs {
				if t.id == id {
					f.tabs = append(f.tabs[:i], f.tabs[i+1:]...)
					return
				}
			}
		}
		switch {
		case f.stubborn:
		case f.closeDelay > 0:
			go func() {
				time.Sleep(f.closeDelay)
				f.mu.Lock()
				defer f.mu.Unlock()
				remove()
			}()
		default:
			remove()
		}
		respond(map[string]any{"success": true})
	case "Target.activateTarget":
		f.visible = p["targetId"].(string)
		respond(map[string]any{})
	case "Page.enable", "Page.setLifecycleEventsEnabled", "Target.detachFromTarget", "DOM.focus", "Input.insertText", "Input.dispatchKeyEvent", "Input.dispatchMouseEvent":
		respond(map[string]any{})
	case "Page.getFrameTree":
		respond(map[string]any{"frameTree": map[string]any{"frame": map[string]any{"id": "F1"}}})
	case "Page.navigate":
		t := f.tabOfSession(session)
		url := p["url"].(string)
		if strings.Contains(url, "unreachable") {
			respond(map[string]any{"frameId": "F1", "loaderId": "L0", "errorText": "net::ERR_NAME_NOT_RESOLVED"})
			return
		}
		t.url, t.title = url, "Title of "+url
		f.seq++
		loader := "L" + string(rune('0'+f.seq))
		respond(map[string]any{"frameId": "F1", "loaderId": loader})
		if !f.noLoadEvent {
			go func() {
				f.emit(session, "Page.lifecycleEvent", map[string]any{"frameId": "F1", "loaderId": loader, "name": "DOMContentLoaded"})
				// 하위 프레임의 load는 세지 않아야 한다.
				f.emit(session, "Page.lifecycleEvent", map[string]any{"frameId": "SUB", "loaderId": "LS", "name": "load"})
				time.Sleep(20 * time.Millisecond)
				f.emit(session, "Page.lifecycleEvent", map[string]any{"frameId": "F1", "loaderId": loader, "name": "load"})
			}()
		}
	case "Page.getNavigationHistory":
		respond(map[string]any{"currentIndex": 1, "entries": []map[string]any{{"id": 10}, {"id": 11}}})
	case "Page.navigateToHistoryEntry", "Page.reload":
		respond(map[string]any{})
		go f.emit(session, "Page.lifecycleEvent", map[string]any{"frameId": "F1", "loaderId": "LH", "name": "load"})
	case "Page.captureScreenshot":
		w := uint32(800)
		if c, ok := p["clip"].(map[string]any); ok {
			w = uint32(c["width"].(float64))
		}
		respond(map[string]any{"data": base64.StdEncoding.EncodeToString(png(w, 100))})
	case "Page.getLayoutMetrics":
		respond(map[string]any{"cssVisualViewport": map[string]any{"pageX": 5, "pageY": 7, "clientWidth": 800, "clientHeight": 600}})
	case "Accessibility.getFullAXTree":
		var raw json.RawMessage = json.RawMessage(f.ax)
		b, _ := json.Marshal(map[string]any{"id": id, "result": map[string]any{"nodes": raw}})
		f.out.Write(append(b, 0))
	case "DOM.scrollIntoViewIfNeeded":
		if int64(p["backendNodeId"].(float64)) == f.missingNode {
			fail(-32000, "Could not find node with given id")
			return
		}
		respond(map[string]any{})
	case "DOM.getContentQuads":
		if int64(p["backendNodeId"].(float64)) == 77 {
			respond(map[string]any{"quads": []any{}})
			return
		}
		respond(map[string]any{"quads": [][]float64{{10, 20, 110, 20, 110, 60, 10, 60}}})
	case "Runtime.evaluate":
		v := "hidden"
		if f.tabOfSession(session) != nil && f.tabOfSession(session).id == f.visible {
			v = "visible"
		}
		respond(map[string]any{"result": map[string]any{"type": "string", "value": v}})
	default:
		fail(-32601, "'"+method+"' wasn't found")
	}
}

const sampleAX = `[
 {"nodeId":"1","ignored":false,"role":{"value":"RootWebArea"},"name":{"value":"Page"},"childIds":["2","3","6","8","9","11"],"backendDOMNodeId":1},
 {"nodeId":"2","ignored":false,"role":{"value":"heading"},"name":{"value":"Welcome"},"properties":[{"name":"level","value":{"value":1}}],"childIds":["20"],"backendDOMNodeId":2},
 {"nodeId":"20","ignored":false,"role":{"value":"StaticText"},"name":{"value":"Welcome"},"childIds":[],"backendDOMNodeId":20},
 {"nodeId":"3","ignored":true,"role":{"value":"generic"},"childIds":["4","5"],"backendDOMNodeId":3},
 {"nodeId":"4","ignored":false,"role":{"value":"link"},"name":{"value":"Docs"},"properties":[{"name":"url","value":{"value":"https://example.com/docs"}},{"name":"focusable","value":{"value":true}}],"childIds":["40"],"backendDOMNodeId":4},
 {"nodeId":"40","ignored":false,"role":{"value":"StaticText"},"name":{"value":"Docs"},"childIds":[],"backendDOMNodeId":40},
 {"nodeId":"5","ignored":false,"role":{"value":"textbox"},"name":{"value":"검색어"},"value":{"value":"안녕"},"properties":[{"name":"focused","value":{"value":true}},{"name":"required","value":{"value":true}}],"childIds":[],"backendDOMNodeId":5},
 {"nodeId":"6","ignored":false,"role":{"value":"paragraph"},"childIds":["7"],"backendDOMNodeId":6},
 {"nodeId":"7","ignored":false,"role":{"value":"StaticText"},"name":{"value":"Some visible text"},"childIds":[],"backendDOMNodeId":7},
 {"nodeId":"8","ignored":false,"role":{"value":"checkbox"},"name":{"value":"Agree"},"properties":[{"name":"checked","value":{"value":"true"}},{"name":"disabled","value":{"value":true}}],"childIds":[],"backendDOMNodeId":8},
 {"nodeId":"9","ignored":false,"role":{"value":"image"},"name":{"value":"Logo"},"childIds":[],"backendDOMNodeId":9},
 {"nodeId":"11","ignored":false,"role":{"value":"StaticText"},"name":{"value":"   "},"childIds":[],"backendDOMNodeId":11}
]`

func newBrowserRig(t *testing.T) (*testRig, *fakeChromium) {
	t.Helper()
	r := newRig(t, nil)
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	f := &fakeChromium{t: t, in: inR, out: outW, ax: sampleAX, visible: "TA", tabs: []*fakeTab{{id: "TA", url: "about:blank", title: "Blank"}}}
	go f.serve()
	b := &browserProc{pid: 1, exited: make(chan struct{})}
	b.cdp = newCDPConn(outR, inW, r.srv.log)
	b.tabs = newTabRegistry(b.cdp)
	r.srv.session.set(b)
	t.Cleanup(func() {
		b.cdp.close()
		inW.Close()
		outW.Close()
		// 데몬이 Chromium에 보낸 모든 메서드는 허용 목록 안이어야 한다.
		f.mu.Lock()
		defer f.mu.Unlock()
		for _, c := range f.log {
			if _, ok := cdpAllowed[c.method]; !ok {
				t.Errorf("the daemon sent %s, which is not on the allowlist", c.method)
			}
			if c.method == "Runtime.evaluate" && c.params["expression"] != visibilityScript {
				t.Errorf("the daemon evaluated %v", c.params["expression"])
			}
		}
	})
	return r, f
}

func TestBrowserOpsNeedARunningBrowser(t *testing.T) {
	r := newRig(t, nil)
	for _, op := range []string{"browser.tabs.list", "browser.read", "browser.navigate", "browser.screenshot", "browser.reload"} {
		args := map[string]any{}
		if op == "browser.navigate" {
			args["url"] = "https://example.com/"
		}
		if rep := r.call(op, args); rep.Err == nil || rep.Err.Code != CodeBrowserDown {
			t.Errorf("%s without a browser: %+v", op, rep)
		}
	}
}

func TestNavigateWaitsForTheMainFrameLoad(t *testing.T) {
	r, f := newBrowserRig(t)
	rep := r.call("browser.navigate", map[string]any{"url": "https://example.com/a"})
	if rep.Err != nil || rep.Result["loaded"] != true || rep.Result["url"] != "https://example.com/a" || rep.Result["title"] != "Title of https://example.com/a" {
		t.Fatalf("navigate: %+v", rep)
	}
	rep = r.call("browser.navigate", map[string]any{"url": "https://unreachable.example/"})
	if rep.Err == nil || rep.Err.Code != CodeBrowserError || !strings.Contains(rep.Err.Message, "ERR_NAME_NOT_RESOLVED") {
		t.Fatalf("navigation error must carry the browser's reason: %+v", rep)
	}
	for _, url := range []string{"javascript:document.cookie", "chrome://settings", "data:text/html,x"} {
		rep = r.call("browser.navigate", map[string]any{"url": url})
		if rep.Err == nil || rep.Err.Code != CodeNotAllowed {
			t.Errorf("%s must be refused by the daemon: %+v", url, rep)
		}
	}
	n := len(f.calls("Page.navigate"))
	if n != 2 {
		t.Errorf("only the two allowed navigations may reach the browser, got %d", n)
	}
	f.noLoadEvent = true
	rep = r.call("browser.navigate", map[string]any{"url": "https://slow.example/", "timeoutSeconds": 0.3})
	if rep.Err == nil || rep.Err.Code != CodeTimeout {
		t.Fatalf("a page that never loads must time out: %+v", rep)
	}
	rep = r.call("browser.navigate", map[string]any{"url": "https://slow.example/", "waitUntil": "none"})
	if rep.Err != nil || rep.Result["loaded"] != false {
		t.Fatalf("waitUntil none returns at once: %+v", rep)
	}
	if rep := r.call("browser.navigate", map[string]any{"url": "https://x.example/", "waitUntil": "whenever"}); rep.Err == nil || rep.Err.Code != CodeBadRequest {
		t.Errorf("unknown waitUntil: %+v", rep)
	}
}

func TestHistoryAndReload(t *testing.T) {
	r, f := newBrowserRig(t)
	for _, op := range []string{"browser.back", "browser.forward", "browser.reload"} {
		rep := r.call(op, map[string]any{"timeoutSeconds": 5})
		if op == "browser.forward" {
			// 예시 기록은 맨 끝에 있으므로 앞으로 갈 곳이 없다.
			if rep.Err == nil || rep.Err.Code != CodeNotFound {
				t.Errorf("forward at the end: %+v", rep)
			}
			continue
		}
		if rep.Err != nil || rep.Result["loaded"] != true {
			t.Errorf("%s: %+v", op, rep)
		}
	}
	if got := f.calls("Page.navigateToHistoryEntry"); len(got) != 1 || got[0].params["entryId"] != float64(10) {
		t.Errorf("back must go to the entry before the current one: %+v", got)
	}
}

func TestReadSummarizesTheAccessibilityTree(t *testing.T) {
	r, _ := newBrowserRig(t)
	rep := r.call("browser.read", map[string]any{})
	if rep.Err != nil {
		t.Fatal(rep.Err)
	}
	var nodes []ReadNode
	b, _ := json.Marshal(rep.Result["nodes"])
	json.Unmarshal(b, &nodes)
	want := []struct{ ref, role, name string }{
		{"e2", "heading", "Welcome"}, {"e4", "link", "Docs"}, {"e5", "textbox", "검색어"},
		{"", "text", "Some visible text"}, {"e8", "checkbox", "Agree"}, {"e9", "image", "Logo"},
	}
	if len(nodes) != len(want) {
		t.Fatalf("got %d nodes: %s", len(nodes), b)
	}
	for i, w := range want {
		if nodes[i].Ref != w.ref || nodes[i].Role != w.role || nodes[i].Name != w.name {
			t.Errorf("node %d = %+v, want %+v", i, nodes[i], w)
		}
	}
	if nodes[0].Level != 1 || nodes[1].URL != "https://example.com/docs" || nodes[2].Value != "안녕" || !nodes[2].Focused || !nodes[2].Required {
		t.Errorf("properties lost: %+v", nodes[:3])
	}
	if nodes[4].Checked == nil || !*nodes[4].Checked || !nodes[4].Disabled {
		t.Errorf("checkbox state lost: %+v", nodes[4])
	}
	rep = r.call("browser.read", map[string]any{"maxNodes": 2})
	if rep.Result["truncated"] != true || len(rep.Result["nodes"].([]any)) != 2 {
		t.Errorf("maxNodes: %+v", rep.Result)
	}
	if rep := r.call("browser.read", map[string]any{"maxNodes": 999999}); rep.Err == nil {
		t.Error("maxNodes over the limit must be refused")
	}
}

func TestClickByRefAndByPoint(t *testing.T) {
	r, f := newBrowserRig(t)
	rep := r.call("browser.click", map[string]any{"ref": "e5"})
	if rep.Err != nil || rep.Result["x"] != float64(60) || rep.Result["y"] != float64(40) {
		t.Fatalf("click by ref must hit the quad's center: %+v", rep)
	}
	if got := f.calls("Input.dispatchMouseEvent"); len(got) != 3 || got[1].params["type"] != "mousePressed" || got[2].params["type"] != "mouseReleased" {
		t.Errorf("mouse events: %+v", got)
	}
	if got := f.calls("Target.activateTarget"); len(got) == 0 {
		t.Error("an input operation must bring its tab to the front")
	}
	rep = r.call("browser.click", map[string]any{"x": 5.5, "y": 6, "button": "right", "clickCount": 2})
	if rep.Err != nil {
		t.Fatalf("click by point: %+v", rep)
	}
	last := f.calls("Input.dispatchMouseEvent")[5]
	if last.params["button"] != "right" || last.params["clickCount"] != float64(2) {
		t.Errorf("button options: %+v", last.params)
	}
	f.missingNode = 99
	if rep := r.call("browser.click", map[string]any{"ref": "e99"}); rep.Err == nil || rep.Err.Code != CodeStaleRef {
		t.Errorf("a vanished element must be stale_ref: %+v", rep)
	}
	if rep := r.call("browser.click", map[string]any{"ref": "e77"}); rep.Err == nil || rep.Err.Code != CodeNotVisible {
		t.Errorf("an element without a box must be not_visible: %+v", rep)
	}
	for _, args := range []map[string]any{{}, {"ref": "e5", "x": 1, "y": 1}, {"x": 1}, {"ref": "nonsense"}, {"x": -5, "y": 3}, {"ref": "e5", "button": "side"}} {
		if rep := r.call("browser.click", args); rep.Err == nil || rep.Err.Code != CodeBadRequest {
			t.Errorf("bad click %v: %+v", args, rep)
		}
	}
}

func TestFillTypeAndKey(t *testing.T) {
	r, f := newBrowserRig(t)
	if rep := r.call("browser.fill", map[string]any{"ref": "e5", "text": "새 값 ✓"}); rep.Err != nil || rep.Result["characters"] != float64(5) {
		t.Fatalf("fill: %+v", rep)
	}
	if got := f.calls("DOM.focus"); len(got) != 1 {
		t.Errorf("fill must focus the element first: %+v", got)
	}
	keys := f.calls("Input.dispatchKeyEvent")
	foundSelectAll := false
	for _, k := range keys {
		if cmds, ok := k.params["commands"].([]any); ok && len(cmds) == 1 && cmds[0] == "selectAll" {
			foundSelectAll = true
		}
	}
	if !foundSelectAll {
		t.Errorf("fill must select the old content first: %+v", keys)
	}
	if got := f.calls("Input.insertText"); len(got) != 1 || got[0].params["text"] != "새 값 ✓" {
		t.Errorf("insertText: %+v", got)
	}
	// 빈 글자는 지우기만 한다.
	before := len(f.calls("Input.insertText"))
	if rep := r.call("browser.fill", map[string]any{"ref": "e5", "text": ""}); rep.Err != nil {
		t.Fatalf("clearing: %+v", rep)
	}
	if len(f.calls("Input.insertText")) != before {
		t.Error("clearing must not insert text")
	}
	if rep := r.call("browser.fill", map[string]any{"text": "x"}); rep.Err == nil || rep.Err.Code != CodeBadRequest {
		t.Errorf("fill without a ref: %+v", rep)
	}
	if rep := r.call("browser.type", map[string]any{"text": "abc"}); rep.Err != nil {
		t.Errorf("type: %+v", rep)
	}
	if rep := r.call("browser.key", map[string]any{"key": "Control+Shift+Z"}); rep.Err != nil {
		t.Errorf("key: %+v", rep)
	}
	if rep := r.call("browser.key", map[string]any{"key": "NoSuchKey"}); rep.Err == nil || rep.Err.Code != CodeBadRequest {
		t.Errorf("bad key: %+v", rep)
	}
	if rep := r.call("browser.type", map[string]any{"text": strings.Repeat("x", maxTypeBytes+1)}); rep.Err == nil {
		t.Error("oversize text must be refused")
	}
}

func TestScreenshotArrivesInChunks(t *testing.T) {
	r, f := newBrowserRig(t)
	rep := r.call("browser.screenshot", map[string]any{})
	if rep.Err != nil || rep.Result["format"] != "png" || rep.Result["width"] != float64(800) || rep.Result["height"] != float64(100) {
		t.Fatalf("screenshot: %+v", rep)
	}
	if !bytes.Equal(rep.data("data"), png(800, 100)) || num(rep.Result["bytes"]) != float64(len(png(800, 100))) {
		t.Error("screenshot bytes differ")
	}
	rep = r.call("browser.screenshot", map[string]any{"clip": map[string]any{"x": 1, "y": 2, "width": 50, "height": 40}})
	if rep.Err != nil || rep.Result["width"] != float64(50) {
		t.Fatalf("clip: %+v", rep)
	}
	clip := f.calls("Page.captureScreenshot")[1].params["clip"].(map[string]any)
	if clip["x"] != float64(6) || clip["y"] != float64(9) {
		t.Errorf("clip must be moved by the viewport's page offset: %+v", clip)
	}
	if rep := r.call("browser.screenshot", map[string]any{"clip": map[string]any{"x": 0, "y": 0, "width": 0, "height": 10}}); rep.Err == nil {
		t.Error("an empty clip must be refused")
	}
}

func TestTabsListNewCloseActivate(t *testing.T) {
	r, f := newBrowserRig(t)
	rep := r.call("browser.tabs.new", map[string]any{"url": "https://example.com/"})
	if rep.Err != nil {
		t.Fatal(rep.Err)
	}
	newID := rep.Result["tab"].(map[string]any)["id"].(string)
	rep = r.call("browser.tabs.list", nil)
	tabs := rep.Result["tabs"].([]any)
	if len(tabs) != 2 {
		t.Fatalf("tabs: %+v", tabs)
	}
	for _, tb := range tabs {
		m := tb.(map[string]any)
		if (m["id"] == newID) != (m["active"] == true) {
			t.Errorf("only the new tab is in front: %+v", tabs)
		}
	}
	if rep := r.call("browser.tabs.activate", map[string]any{"tab": "TA"}); rep.Err != nil {
		t.Fatal(rep.Err)
	}
	if f.visible != "TA" {
		t.Error("activate did not reach the browser")
	}
	if rep := r.call("browser.tabs.close", map[string]any{"tab": newID}); rep.Err != nil {
		t.Fatal(rep.Err)
	}
	if rep := r.call("browser.tabs.close", map[string]any{}); rep.Err == nil {
		t.Error("close needs a tab")
	}
	if rep := r.call("browser.tabs.new", map[string]any{"url": "javascript:1"}); rep.Err == nil || rep.Err.Code != CodeNotAllowed {
		t.Errorf("new tab with a script URL: %+v", rep)
	}
	if rep := r.call("browser.read", map[string]any{"tab": "NOPE"}); rep.Err == nil || rep.Err.Code != CodeNotFound {
		t.Errorf("unknown tab: %+v", rep)
	}
}

func TestTabCloseWaitsUntilTheTabIsGone(t *testing.T) {
	r, f := newBrowserRig(t)
	f.closeDelay = 150 * time.Millisecond
	id := r.call("browser.tabs.new", map[string]any{"url": "https://example.com/"}).Result["tab"].(map[string]any)["id"].(string)
	rep := r.call("browser.tabs.close", map[string]any{"tab": id})
	if rep.Err != nil || rep.Result["closed"] != true {
		t.Fatalf("close: %+v", rep)
	}
	for _, tb := range r.call("browser.tabs.list", nil).Result["tabs"].([]any) {
		if tb.(map[string]any)["id"] == id {
			t.Fatal("a tab listed right after its close was acknowledged")
		}
	}
	// 닫히지 않는 탭(닫기 전 확인 창)은 제한 시간 뒤 closed=false로 알린다.
	old := tabCloseWait
	tabCloseWait = 200 * time.Millisecond
	defer func() { tabCloseWait = old }()
	f.stubborn = true
	id = r.call("browser.tabs.new", map[string]any{"url": "https://example.com/"}).Result["tab"].(map[string]any)["id"].(string)
	if rep := r.call("browser.tabs.close", map[string]any{"tab": id}); rep.Err != nil || rep.Result["closed"] != false {
		t.Fatalf("a tab that stays open must be reported as not closed: %+v", rep)
	}
}

func TestVanishedBackendNodeIsAStaleRef(t *testing.T) {
	for _, msg := range []string{"Could not find node with given id", "No node found for given backend id", "Node with given id does not belong to the document"} {
		err := mapCDPError(&CDPError{Method: "DOM.scrollIntoViewIfNeeded", Message: msg})
		var rpc *RPCError
		if !errors.As(err, &rpc) || rpc.Code != CodeStaleRef {
			t.Errorf("%q must map to stale_ref, got %v", msg, err)
		}
	}
}

func TestScroll(t *testing.T) {
	r, f := newBrowserRig(t)
	if rep := r.call("browser.scroll", map[string]any{"deltaY": 300}); rep.Err != nil {
		t.Fatal(rep.Err)
	}
	ev := f.calls("Input.dispatchMouseEvent")[0].params
	if ev["type"] != "mouseWheel" || ev["x"] != float64(400) || ev["y"] != float64(300) || ev["deltaY"] != float64(300) {
		t.Errorf("wheel event: %+v", ev)
	}
	if rep := r.call("browser.scroll", map[string]any{"ref": "e5"}); rep.Err != nil {
		t.Errorf("scroll to ref: %+v", rep)
	}
	if rep := r.call("browser.scroll", map[string]any{}); rep.Err == nil {
		t.Error("scroll with nothing to do must be refused")
	}
}
