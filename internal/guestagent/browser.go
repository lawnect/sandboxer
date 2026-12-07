package guestagent

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"math"
	"strconv"
	"strings"
	"time"
)

// 탐색을 기다리는 기본 시간(초).
const defaultNavigateSeconds = 30

// 화면 찍기 결과의 상한(바이트).
const maxScreenshotBytes = 64 << 20

func (s *Server) registerBrowserOps() {
	for name, h := range map[string]handler{
		"browser.tabs.list":     s.opTabsList,
		"browser.tabs.new":      s.opTabsNew,
		"browser.tabs.close":    s.opTabsClose,
		"browser.tabs.activate": s.opTabsActivate,
		"browser.navigate":      s.opNavigate,
		"browser.back":          s.opHistory,
		"browser.forward":       s.opHistory,
		"browser.reload":        s.opHistory,
		"browser.screenshot":    s.opScreenshot,
		"browser.read":          s.opRead,
		"browser.click":         s.opClick,
		"browser.type":          s.opType,
		"browser.fill":          s.opFill,
		"browser.key":           s.opKey,
		"browser.scroll":        s.opScroll,
	} {
		s.handlers[name] = h
	}
}

// browser는 지금 도는 Chromium을 돌려준다. 없으면 시작하라고 안내하는 오류다.
func (s *Server) browser() (*browserProc, error) {
	b := s.session.current()
	if b == nil {
		return nil, rpcErr(CodeBrowserDown, "browser is not running; call session.start")
	}
	return b, nil
}

// tabInfo는 탭 목록의 한 항목이다.
type tabInfo struct {
	ID     string `json:"id"`
	URL    string `json:"url"`
	Title  string `json:"title"`
	Active bool   `json:"active"`
}

func (s *Server) listTabs(ctx context.Context, b *browserProc) ([]tabInfo, error) {
	var out struct {
		TargetInfos []struct {
			TargetID string `json:"targetId"`
			Type     string `json:"type"`
			Title    string `json:"title"`
			URL      string `json:"url"`
		} `json:"targetInfos"`
	}
	if err := b.cdp.callInto(ctx, "", "Target.getTargets", nil, &out); err != nil {
		return nil, mapCDPError(err)
	}
	var tabs []tabInfo
	for _, t := range out.TargetInfos {
		if t.Type != "page" || strings.HasPrefix(t.URL, "devtools://") {
			continue
		}
		tabs = append(tabs, tabInfo{ID: t.TargetID, URL: t.URL, Title: t.Title})
	}
	switch len(tabs) {
	case 0:
	case 1:
		tabs[0].Active = true
	default:
		// 앞에 보이는 탭을 고정 스크립트(document.visibilityState)로 읽는다. 읽지 못하면 앞이 아닌 것으로 본다.
		for i := range tabs {
			vctx, cancel := context.WithTimeout(ctx, visibilityTimeout)
			tabs[i].Active = s.tabVisible(vctx, b, tabs[i].ID)
			cancel()
			if tabs[i].Active {
				break
			}
		}
	}
	return tabs, nil
}

func (s *Server) tabVisible(ctx context.Context, b *browserProc, targetID string) bool {
	ts, err := b.tabs.session(ctx, targetID)
	if err != nil {
		return false
	}
	var out struct {
		Result struct {
			Value string `json:"value"`
		} `json:"result"`
	}
	err = b.tabs.callTab(ctx, ts, "Runtime.evaluate", map[string]any{"expression": visibilityScript, "returnByValue": true}, &out)
	return err == nil && out.Result.Value == "visible"
}

// resolveTab은 탭 id를 정한다. 비어 있으면 앞에 보이는 탭(없으면 첫 탭)이다.
// 명시한 id도 일반 페이지 탭인지 확인해 service_worker나 devtools 대상에 붙지 않게 한다.
func (s *Server) resolveTab(ctx context.Context, b *browserProc, id string) (*tabSession, error) {
	if id == "" {
		tabs, err := s.listTabs(ctx, b)
		if err != nil {
			return nil, err
		}
		if len(tabs) == 0 {
			return nil, rpcErr(CodeNotFound, "the browser has no open tab")
		}
		id = tabs[0].ID
		for _, t := range tabs {
			if t.Active {
				id = t.ID
				break
			}
		}
	} else if err := s.requirePageTab(ctx, b, id); err != nil {
		return nil, err
	}
	return b.tabs.session(ctx, id)
}

func (s *Server) requirePageTab(ctx context.Context, b *browserProc, id string) error {
	tabs, err := s.listTabsLite(ctx, b)
	if err != nil {
		return err
	}
	for _, t := range tabs {
		if t.ID == id {
			return nil
		}
	}
	return rpcErr(CodeNotFound, "no such tab")
}

func (s *Server) opTabsList(r *request) (any, error) {
	if err := r.decode(&struct{}{}); err != nil {
		return nil, err
	}
	b, err := s.browser()
	if err != nil {
		return nil, err
	}
	tabs, err := s.listTabs(r.ctx, b)
	if err != nil {
		return nil, err
	}
	if tabs == nil {
		tabs = []tabInfo{}
	}
	return map[string]any{"tabs": tabs}, nil
}

type tabsNewArgs struct {
	URL string `json:"url"`
}

func (s *Server) opTabsNew(r *request) (any, error) {
	var a tabsNewArgs
	if err := r.decode(&a); err != nil {
		return nil, err
	}
	if a.URL == "" {
		a.URL = "about:blank"
	}
	if err := checkURL(a.URL); err != nil {
		return nil, err
	}
	b, err := s.browser()
	if err != nil {
		return nil, err
	}
	var out struct {
		TargetID string `json:"targetId"`
	}
	if err := b.cdp.callInto(r.ctx, "", "Target.createTarget", map[string]any{"url": a.URL}, &out); err != nil {
		return nil, mapCDPError(err)
	}
	return map[string]any{"tab": map[string]string{"id": out.TargetID}}, nil
}

func (s *Server) opTabsClose(r *request) (any, error) {
	var a struct {
		Tab string `json:"tab"`
	}
	if err := r.decode(&a); err != nil {
		return nil, err
	}
	if a.Tab == "" {
		return nil, rpcErr(CodeBadRequest, "tab is required")
	}
	b, err := s.browser()
	if err != nil {
		return nil, err
	}
	if err := s.requirePageTab(r.ctx, b, a.Tab); err != nil {
		return nil, err
	}
	if err := b.cdp.callInto(r.ctx, "", "Target.closeTarget", map[string]any{"targetId": a.Tab}, nil); err != nil {
		return nil, mapCDPError(err)
	}
	// 닫는 일은 비동기다. 목록에서 사라질 때까지 기다려 곧바로 이어지는 목록 조회가 닫힌 탭을 보여 주지 않게 한다.
	// 닫기 전 확인 창(beforeunload)이 막으면 제한 시간 뒤 closed=false로 돌려준다.
	deadline := time.Now().Add(tabCloseWait)
	for {
		tabs, err := s.listTabsLite(r.ctx, b)
		if err != nil {
			return nil, err
		}
		gone := true
		for _, t := range tabs {
			if t.ID == a.Tab {
				gone = false
			}
		}
		if gone {
			return map[string]bool{"closed": true}, nil
		}
		if time.Now().After(deadline) {
			s.log.Warnf("tab %s did not close within %s", a.Tab, tabCloseWait)
			return map[string]bool{"closed": false}, nil
		}
		select {
		case <-r.ctx.Done():
			return nil, rpcErr(CodeCancelled, "request cancelled")
		case <-time.After(40 * time.Millisecond):
		}
	}
}

func (s *Server) opTabsActivate(r *request) (any, error) {
	var a struct {
		Tab string `json:"tab"`
	}
	if err := r.decode(&a); err != nil {
		return nil, err
	}
	if a.Tab == "" {
		return nil, rpcErr(CodeBadRequest, "tab is required")
	}
	b, err := s.browser()
	if err != nil {
		return nil, err
	}
	if err := s.requirePageTab(r.ctx, b, a.Tab); err != nil {
		return nil, err
	}
	if err := b.cdp.callInto(r.ctx, "", "Target.activateTarget", map[string]any{"targetId": a.Tab}, nil); err != nil {
		return nil, mapCDPError(err)
	}
	return map[string]bool{"activated": true}, nil
}

// activate는 탭을 앞으로 가져온다. 화면 찍기와 입력은 앞에 보이는 탭에서만 믿을 수 있다.
func (s *Server) activate(ctx context.Context, b *browserProc, ts *tabSession) error {
	if err := b.cdp.callInto(ctx, "", "Target.activateTarget", map[string]any{"targetId": ts.targetID}, nil); err != nil {
		return mapCDPError(err)
	}
	return nil
}

var waitEvents = map[string]string{"": "load", "load": "load", "domcontentloaded": "DOMContentLoaded", "networkidle": "networkIdle"}

type navigateArgs struct {
	URL            string  `json:"url"`
	Tab            string  `json:"tab"`
	WaitUntil      string  `json:"waitUntil"`
	TimeoutSeconds float64 `json:"timeoutSeconds"`
}

// waitSpec은 탐색 뒤 기다릴 이벤트와 시간을 정한다. event가 비면 기다리지 않는다.
func waitSpec(waitUntil string, seconds float64) (event string, timeout time.Duration, err error) {
	if waitUntil == "none" {
		return "", 0, nil
	}
	event, ok := waitEvents[waitUntil]
	if !ok {
		return "", 0, rpcErr(CodeBadRequest, `waitUntil must be "load", "domcontentloaded", "networkidle" or "none"`)
	}
	if seconds < 0 || seconds > 600 {
		return "", 0, rpcErr(CodeBadRequest, "timeoutSeconds must be between 0 and 600")
	}
	if seconds == 0 {
		seconds = defaultNavigateSeconds
	}
	return event, time.Duration(seconds * float64(time.Second)), nil
}

func (s *Server) opNavigate(r *request) (any, error) {
	var a navigateArgs
	if err := r.decode(&a); err != nil {
		return nil, err
	}
	if err := checkURL(a.URL); err != nil {
		return nil, err
	}
	event, timeout, err := waitSpec(a.WaitUntil, a.TimeoutSeconds)
	if err != nil {
		return nil, err
	}
	b, err := s.browser()
	if err != nil {
		return nil, err
	}
	ts, err := s.resolveTab(r.ctx, b, a.Tab)
	if err != nil {
		return nil, err
	}
	before := ts.mark()
	var nav struct {
		FrameID   string `json:"frameId"`
		LoaderID  string `json:"loaderId"`
		ErrorText string `json:"errorText"`
		Download  bool   `json:"isDownload"`
	}
	if err := b.tabs.callTab(r.ctx, ts, "Page.navigate", map[string]any{"url": a.URL}, &nav); err != nil {
		return nil, err
	}
	if nav.ErrorText != "" {
		return nil, rpcErr(CodeBrowserError, "navigation to %s failed: %s", a.URL, nav.ErrorText)
	}
	loaded := false
	if nav.Download {
		return map[string]any{"tab": ts.targetID, "download": true, "loaded": false}, nil
	}
	if event != "" && nav.LoaderID != "" {
		wctx, cancel := context.WithTimeout(r.ctx, timeout)
		defer cancel()
		if err := ts.waitFor(wctx, before, event, nav.FrameID, nav.LoaderID); err != nil {
			if wctx.Err() != nil && r.ctx.Err() == nil {
				return nil, rpcErr(CodeTimeout, "%s did not reach %q within %.0f seconds", a.URL, event, timeout.Seconds())
			}
			return nil, err
		}
		loaded = true
	}
	return s.pageSummary(r.ctx, b, ts, loaded)
}

// pageSummary는 탭의 지금 주소와 제목을 돌려준다.
func (s *Server) pageSummary(ctx context.Context, b *browserProc, ts *tabSession, loaded bool) (any, error) {
	tabs, err := s.listTabsLite(ctx, b)
	if err != nil {
		return nil, err
	}
	out := map[string]any{"tab": ts.targetID, "loaded": loaded}
	for _, t := range tabs {
		if t.ID == ts.targetID {
			out["url"], out["title"] = t.URL, t.Title
		}
	}
	return out, nil
}

// listTabsLite는 보이는지 확인하지 않고 목록만 읽는다.
func (s *Server) listTabsLite(ctx context.Context, b *browserProc) ([]tabInfo, error) {
	var out struct {
		TargetInfos []struct {
			TargetID string `json:"targetId"`
			Type     string `json:"type"`
			Title    string `json:"title"`
			URL      string `json:"url"`
		} `json:"targetInfos"`
	}
	if err := b.cdp.callInto(ctx, "", "Target.getTargets", nil, &out); err != nil {
		return nil, mapCDPError(err)
	}
	var tabs []tabInfo
	for _, t := range out.TargetInfos {
		if t.Type == "page" && !strings.HasPrefix(t.URL, "devtools://") {
			tabs = append(tabs, tabInfo{ID: t.TargetID, URL: t.URL, Title: t.Title})
		}
	}
	return tabs, nil
}

type historyArgs struct {
	Tab            string  `json:"tab"`
	WaitUntil      string  `json:"waitUntil"`
	TimeoutSeconds float64 `json:"timeoutSeconds"`
}

func (s *Server) opHistory(r *request) (any, error) {
	var a historyArgs
	if err := r.decode(&a); err != nil {
		return nil, err
	}
	event, timeout, err := waitSpec(a.WaitUntil, a.TimeoutSeconds)
	if err != nil {
		return nil, err
	}
	b, err := s.browser()
	if err != nil {
		return nil, err
	}
	ts, err := s.resolveTab(r.ctx, b, a.Tab)
	if err != nil {
		return nil, err
	}
	frameID, err := s.mainFrame(r.ctx, b, ts)
	if err != nil {
		return nil, err
	}
	before := ts.mark()
	if r.op == "browser.reload" {
		if err := b.tabs.callTab(r.ctx, ts, "Page.reload", nil, nil); err != nil {
			return nil, err
		}
	} else {
		var hist struct {
			CurrentIndex int `json:"currentIndex"`
			Entries      []struct {
				ID int `json:"id"`
			} `json:"entries"`
		}
		if err := b.tabs.callTab(r.ctx, ts, "Page.getNavigationHistory", nil, &hist); err != nil {
			return nil, err
		}
		next := hist.CurrentIndex - 1
		if r.op == "browser.forward" {
			next = hist.CurrentIndex + 1
		}
		if next < 0 || next >= len(hist.Entries) {
			return nil, rpcErr(CodeNotFound, "there is no history entry in that direction")
		}
		if err := b.tabs.callTab(r.ctx, ts, "Page.navigateToHistoryEntry", map[string]any{"entryId": hist.Entries[next].ID}, nil); err != nil {
			return nil, err
		}
	}
	loaded := false
	if event != "" {
		wctx, cancel := context.WithTimeout(r.ctx, timeout)
		defer cancel()
		if err := ts.waitFor(wctx, before, event, frameID, ""); err != nil {
			if wctx.Err() != nil && r.ctx.Err() == nil {
				return nil, rpcErr(CodeTimeout, "the page did not reach %q within %.0f seconds", event, timeout.Seconds())
			}
			return nil, err
		}
		loaded = true
	}
	return s.pageSummary(r.ctx, b, ts, loaded)
}

func (s *Server) mainFrame(ctx context.Context, b *browserProc, ts *tabSession) (string, error) {
	var tree struct {
		FrameTree struct {
			Frame struct {
				ID string `json:"id"`
			} `json:"frame"`
		} `json:"frameTree"`
	}
	if err := b.tabs.callTab(ctx, ts, "Page.getFrameTree", nil, &tree); err != nil {
		return "", err
	}
	return tree.FrameTree.Frame.ID, nil
}

type screenshotArgs struct {
	Tab  string `json:"tab"`
	Clip *struct {
		X      float64 `json:"x"`
		Y      float64 `json:"y"`
		Width  float64 `json:"width"`
		Height float64 `json:"height"`
	} `json:"clip"`
}

// opScreenshot은 탭의 보이는 영역(또는 clip 영역)을 PNG로 찍어 data 이벤트 조각으로 보낸다.
// clip은 보이는 영역 왼쪽 위를 (0,0)으로 하는 CSS 화소 좌표다.
func (s *Server) opScreenshot(r *request) (any, error) {
	var a screenshotArgs
	if err := r.decode(&a); err != nil {
		return nil, err
	}
	b, err := s.browser()
	if err != nil {
		return nil, err
	}
	ts, err := s.resolveTab(r.ctx, b, a.Tab)
	if err != nil {
		return nil, err
	}
	if err := s.activate(r.ctx, b, ts); err != nil {
		return nil, err
	}
	params := map[string]any{"format": "png", "fromSurface": true}
	if a.Clip != nil {
		c := a.Clip
		if math.IsNaN(c.X) || math.IsInf(c.X, 0) || math.IsNaN(c.Y) || math.IsInf(c.Y, 0) ||
			math.IsNaN(c.Width) || math.IsInf(c.Width, 0) || math.IsNaN(c.Height) || math.IsInf(c.Height, 0) ||
			!(c.Width > 0 && c.Height > 0) || c.X < 0 || c.Y < 0 ||
			c.X > 1e6 || c.Y > 1e6 || c.Width > 16384 || c.Height > 16384 {
			return nil, rpcErr(CodeBadRequest, "clip needs finite x, y >= 0 and width, height between 1 and 16384")
		}
		var m struct {
			Visual struct {
				PageX float64 `json:"pageX"`
				PageY float64 `json:"pageY"`
			} `json:"cssVisualViewport"`
		}
		if err := b.tabs.callTab(r.ctx, ts, "Page.getLayoutMetrics", nil, &m); err != nil {
			return nil, err
		}
		params["clip"] = map[string]any{"x": c.X + m.Visual.PageX, "y": c.Y + m.Visual.PageY, "width": c.Width, "height": c.Height, "scale": 1}
	}
	var shot struct {
		Data string `json:"data"`
	}
	if err := b.tabs.callTab(r.ctx, ts, "Page.captureScreenshot", params, &shot); err != nil {
		return nil, err
	}
	png, err := base64.StdEncoding.DecodeString(shot.Data)
	if err != nil || len(png) < 24 {
		return nil, rpcErr(CodeBrowserError, "the browser returned an invalid screenshot")
	}
	if len(png) > maxScreenshotBytes {
		return nil, rpcErr(CodeTooLarge, "screenshot is %d bytes; ask for a smaller clip", len(png))
	}
	if err := r.chunk(png); err != nil {
		return nil, err
	}
	// PNG 머리글(IHDR)에서 크기를 읽는다.
	return map[string]any{
		"format": "png", "bytes": len(png),
		"width": binary.BigEndian.Uint32(png[16:20]), "height": binary.BigEndian.Uint32(png[20:24]),
	}, nil
}

// --- 읽기 ---

type axValue struct {
	Value json.RawMessage `json:"value"`
}

type axNode struct {
	NodeID           string   `json:"nodeId"`
	Ignored          bool     `json:"ignored"`
	Role             axValue  `json:"role"`
	Name             axValue  `json:"name"`
	Value            axValue  `json:"value"`
	Properties       []axProp `json:"properties"`
	ChildIDs         []string `json:"childIds"`
	BackendDOMNodeID int64    `json:"backendDOMNodeId"`
}

type axProp struct {
	Name  string  `json:"name"`
	Value axValue `json:"value"`
}

func (v axValue) text() string {
	var s string
	if json.Unmarshal(v.Value, &s) == nil {
		return s
	}
	var f float64
	if json.Unmarshal(v.Value, &f) == nil {
		return strconv.FormatFloat(f, 'f', -1, 64)
	}
	return ""
}

func (v axValue) boolean() (bool, bool) {
	var b bool
	if json.Unmarshal(v.Value, &b) == nil {
		return b, true
	}
	if s := v.text(); s == "true" {
		return true, true
	} else if s == "false" || s == "mixed" {
		return false, true
	}
	return false, false
}

// ReadNode는 browser.read가 돌려주는 요소 하나다.
type ReadNode struct {
	Ref      string `json:"ref,omitempty"`
	Role     string `json:"role"`
	Name     string `json:"name,omitempty"`
	Value    string `json:"value,omitempty"`
	URL      string `json:"url,omitempty"`
	Level    int    `json:"level,omitempty"`
	Focused  bool   `json:"focused,omitempty"`
	Checked  *bool  `json:"checked,omitempty"`
	Disabled bool   `json:"disabled,omitempty"`
	Expanded *bool  `json:"expanded,omitempty"`
	Selected bool   `json:"selected,omitempty"`
	Required bool   `json:"required,omitempty"`
	ReadOnly bool   `json:"readonly,omitempty"`
}

// 조작할 수 있는 요소로 보는 역할. ref를 붙인다.
var interactiveRoles = map[string]bool{
	"link": true, "button": true, "textbox": true, "searchbox": true, "combobox": true, "listbox": true,
	"checkbox": true, "radio": true, "switch": true, "slider": true, "spinbutton": true,
	"menuitem": true, "menuitemcheckbox": true, "menuitemradio": true, "tab": true, "option": true,
	"treeitem": true, "textfield": true, "PopUpButton": true, "DisclosureTriangle": true, "ComboBoxSelect": true,
}

// 안쪽 글자가 이름에 이미 들어 있어 내려가지 않는 역할.
var leafRoles = map[string]bool{
	"link": true, "button": true, "heading": true, "option": true, "menuitem": true, "tab": true,
	"checkbox": true, "radio": true, "switch": true, "menuitemcheckbox": true, "menuitemradio": true,
	"treeitem": true, "PopUpButton": true, "DisclosureTriangle": true,
}

const (
	defaultReadNodes = 500
	maxReadNodes     = 5000
	maxNodeText      = 1000
)

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	cut := n
	for cut > 0 && !isRuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "…"
}

func isRuneStart(b byte) bool { return b&0xC0 != 0x80 }

// summarizeAX는 접근성 트리를 문서 순서의 요소 목록으로 줄인다.
func summarizeAX(nodes []axNode, limit int) ([]ReadNode, bool) {
	byID := make(map[string]*axNode, len(nodes))
	var root *axNode
	for i := range nodes {
		byID[nodes[i].NodeID] = &nodes[i]
		if root == nil {
			root = &nodes[i]
		}
	}
	const maxReadPayload = MaxFrameBytes - 128<<10
	usedBytes := 0
	var out []ReadNode
	truncated := false
	var walk func(n *axNode, depth int)
	walk = func(n *axNode, depth int) {
		if truncated || depth > 200 {
			return
		}
		role, name := n.Role.text(), n.Name.text()
		descend := true
		if !n.Ignored {
			node := ReadNode{Role: role, Name: clip(name, maxNodeText)}
			emit := false
			switch {
			case interactiveRoles[role]:
				emit = true
			case role == "heading":
				emit = name != ""
			case role == "StaticText":
				node.Role = "text"
				emit = strings.TrimSpace(name) != ""
			case role == "image" || role == "img":
				node.Role = "image"
				emit = name != ""
			case role == "RootWebArea" || role == "WebArea":
				emit = false
			}
			if emit {
				if n.BackendDOMNodeID != 0 && node.Role != "text" {
					node.Ref = "e" + strconv.FormatInt(n.BackendDOMNodeID, 10)
				}
				node.Value = clip(n.Value.text(), maxNodeText)
				for _, p := range n.Properties {
					switch p.Name {
					case "url":
						node.URL = clip(p.Value.text(), 2048)
					case "level":
						node.Level, _ = strconv.Atoi(p.Value.text())
					case "focused":
						node.Focused, _ = p.Value.boolean()
					case "checked":
						if v, ok := p.Value.boolean(); ok {
							node.Checked = &v
						}
					case "disabled":
						node.Disabled, _ = p.Value.boolean()
					case "expanded":
						if v, ok := p.Value.boolean(); ok {
							node.Expanded = &v
						}
					case "selected":
						node.Selected, _ = p.Value.boolean()
					case "required":
						node.Required, _ = p.Value.boolean()
					case "readonly":
						node.ReadOnly, _ = p.Value.boolean()
					}
				}
				if len(out) >= limit {
					truncated = true
					return
				}
				est := len(node.Ref) + len(node.Role) + len(node.Name) + len(node.Value) + len(node.URL) + 128
				if usedBytes+est > maxReadPayload {
					truncated = true
					return
				}
				usedBytes += est
				out = append(out, node)
				if leafRoles[role] || role == "StaticText" {
					descend = false
				}
			}
		}
		if descend {
			for _, id := range n.ChildIDs {
				if c := byID[id]; c != nil {
					walk(c, depth+1)
				}
			}
		}
	}
	if root != nil {
		walk(root, 0)
	}
	return out, truncated
}

type readArgs2 struct {
	Tab      string `json:"tab"`
	MaxNodes int    `json:"maxNodes"`
}

func (s *Server) opRead(r *request) (any, error) {
	var a readArgs2
	if err := r.decode(&a); err != nil {
		return nil, err
	}
	limit := a.MaxNodes
	if limit < 0 || limit > maxReadNodes {
		return nil, rpcErr(CodeBadRequest, "maxNodes must be between 0 and %d", maxReadNodes)
	}
	if limit == 0 {
		limit = defaultReadNodes
	}
	b, err := s.browser()
	if err != nil {
		return nil, err
	}
	ts, err := s.resolveTab(r.ctx, b, a.Tab)
	if err != nil {
		return nil, err
	}
	var tree struct {
		Nodes []axNode `json:"nodes"`
	}
	if err := b.tabs.callTab(r.ctx, ts, "Accessibility.getFullAXTree", nil, &tree); err != nil {
		return nil, err
	}
	nodes, truncated := summarizeAX(tree.Nodes, limit)
	if nodes == nil {
		nodes = []ReadNode{}
	}
	out, err := s.pageSummary(r.ctx, b, ts, true)
	if err != nil {
		return nil, err
	}
	m := out.(map[string]any)
	delete(m, "loaded")
	m["nodes"] = nodes
	m["truncated"] = truncated
	return m, nil
}

// --- 조작 ---

// parseRef는 "e123" 같은 요소 참조에서 DOM 노드 번호를 꺼낸다.
func parseRef(ref string) (int64, error) {
	if len(ref) < 2 || ref[0] != 'e' {
		return 0, rpcErr(CodeBadRequest, "ref %q is not a ref from browser.read", ref)
	}
	n, err := strconv.ParseInt(ref[1:], 10, 64)
	if err != nil || n <= 0 {
		return 0, rpcErr(CodeBadRequest, "ref %q is not a ref from browser.read", ref)
	}
	return n, nil
}

// elementCenter는 요소를 화면 안으로 스크롤하고 가운데 좌표(보이는 영역 기준 CSS 화소)를 돌려준다.
func (s *Server) elementCenter(ctx context.Context, b *browserProc, ts *tabSession, node int64) (float64, float64, error) {
	if err := b.tabs.callTab(ctx, ts, "DOM.scrollIntoViewIfNeeded", map[string]any{"backendNodeId": node}, nil); err != nil {
		return 0, 0, err
	}
	var q struct {
		Quads [][]float64 `json:"quads"`
	}
	if err := b.tabs.callTab(ctx, ts, "DOM.getContentQuads", map[string]any{"backendNodeId": node}, &q); err != nil {
		return 0, 0, err
	}
	for _, quad := range q.Quads {
		if len(quad) != 8 {
			continue
		}
		area := 0.0
		for i := 0; i < 4; i++ {
			j := (i + 1) % 4
			area += quad[2*i]*quad[2*j+1] - quad[2*j]*quad[2*i+1]
		}
		if math.Abs(area) < 1 {
			continue
		}
		return (quad[0] + quad[2] + quad[4] + quad[6]) / 4, (quad[1] + quad[3] + quad[5] + quad[7]) / 4, nil
	}
	return 0, 0, rpcErr(CodeNotVisible, "the element has no visible box")
}

type clickArgs struct {
	Tab        string   `json:"tab"`
	Ref        string   `json:"ref"`
	X          *float64 `json:"x"`
	Y          *float64 `json:"y"`
	Button     string   `json:"button"`
	ClickCount int      `json:"clickCount"`
}

func (s *Server) opClick(r *request) (any, error) {
	var a clickArgs
	if err := r.decode(&a); err != nil {
		return nil, err
	}
	button := a.Button
	if button == "" {
		button = "left"
	}
	if button != "left" && button != "right" && button != "middle" {
		return nil, rpcErr(CodeBadRequest, `button must be "left", "right" or "middle"`)
	}
	count := a.ClickCount
	if count == 0 {
		count = 1
	}
	if count < 1 || count > 3 {
		return nil, rpcErr(CodeBadRequest, "clickCount must be 1 to 3")
	}
	if (a.Ref == "") == (a.X == nil || a.Y == nil) {
		return nil, rpcErr(CodeBadRequest, "give either ref or both x and y")
	}
	b, err := s.browser()
	if err != nil {
		return nil, err
	}
	ts, err := s.resolveTab(r.ctx, b, a.Tab)
	if err != nil {
		return nil, err
	}
	if err := s.activate(r.ctx, b, ts); err != nil {
		return nil, err
	}
	var x, y float64
	if a.Ref != "" {
		node, err := parseRef(a.Ref)
		if err != nil {
			return nil, err
		}
		if x, y, err = s.elementCenter(r.ctx, b, ts, node); err != nil {
			return nil, err
		}
	} else {
		x, y = *a.X, *a.Y
		if math.IsNaN(x) || math.IsNaN(y) || x < 0 || y < 0 || x > 1e6 || y > 1e6 {
			return nil, rpcErr(CodeBadRequest, "x and y must be coordinates inside the page")
		}
	}
	for _, ev := range []map[string]any{
		{"type": "mouseMoved", "x": x, "y": y},
		{"type": "mousePressed", "x": x, "y": y, "button": button, "clickCount": count},
		{"type": "mouseReleased", "x": x, "y": y, "button": button, "clickCount": count},
	} {
		if err := b.tabs.callTab(r.ctx, ts, "Input.dispatchMouseEvent", ev, nil); err != nil {
			return nil, err
		}
	}
	return map[string]float64{"x": x, "y": y}, nil
}

// focusRef는 요소에 초점을 준다.
func (s *Server) focusRef(ctx context.Context, b *browserProc, ts *tabSession, ref string) error {
	node, err := parseRef(ref)
	if err != nil {
		return err
	}
	return b.tabs.callTab(ctx, ts, "DOM.focus", map[string]any{"backendNodeId": node}, nil)
}

const maxTypeBytes = 1 << 20

type typeArgs struct {
	Tab  string `json:"tab"`
	Ref  string `json:"ref"`
	Text string `json:"text"`
}

// opType은 초점이 있는 요소(ref가 있으면 그 요소)의 커서 위치에 글자를 넣는다. 한글 등 모든 유니코드를 그대로 넣는다.
func (s *Server) opType(r *request) (any, error) {
	return s.typeOrFill(r, false)
}

// opFill은 요소의 내용을 모두 지우고 글자를 채운다. 빈 글자면 지우기만 한다.
func (s *Server) opFill(r *request) (any, error) {
	return s.typeOrFill(r, true)
}

func (s *Server) typeOrFill(r *request, replace bool) (any, error) {
	var a typeArgs
	if err := r.decode(&a); err != nil {
		return nil, err
	}
	if len(a.Text) > maxTypeBytes {
		return nil, rpcErr(CodeTooLarge, "text is larger than %d bytes", maxTypeBytes)
	}
	if replace && a.Ref == "" {
		return nil, rpcErr(CodeBadRequest, "fill needs the ref of an input field")
	}
	b, err := s.browser()
	if err != nil {
		return nil, err
	}
	ts, err := s.resolveTab(r.ctx, b, a.Tab)
	if err != nil {
		return nil, err
	}
	if err := s.activate(r.ctx, b, ts); err != nil {
		return nil, err
	}
	if a.Ref != "" {
		if err := s.focusRef(r.ctx, b, ts, a.Ref); err != nil {
			return nil, err
		}
	}
	if replace {
		sel, _ := parseKey("Control+A")
		if err := s.pressKey(r.ctx, b, ts, sel); err != nil {
			return nil, err
		}
		if a.Text == "" {
			del, _ := parseKey("Delete")
			if err := s.pressKey(r.ctx, b, ts, del); err != nil {
				return nil, err
			}
		}
	}
	if a.Text != "" {
		if err := b.tabs.callTab(r.ctx, ts, "Input.insertText", map[string]any{"text": a.Text}, nil); err != nil {
			return nil, err
		}
	}
	return map[string]int{"characters": len([]rune(a.Text))}, nil
}

// pressKey는 키 조합 하나를 누르고 뗀다. 수식키는 먼저 누르고 나중에 뗀다.
func (s *Server) pressKey(ctx context.Context, b *browserProc, ts *tabSession, k keyCombo) error {
	send := func(p map[string]any) error {
		return b.tabs.callTab(ctx, ts, "Input.dispatchKeyEvent", p, nil)
	}
	mask := 0
	for _, m := range k.modifiers {
		mask |= modBit(m.key)
		if err := send(map[string]any{"type": "rawKeyDown", "modifiers": mask, "key": m.key, "code": m.code, "windowsVirtualKeyCode": m.vk}); err != nil {
			return err
		}
	}
	down := map[string]any{"type": "rawKeyDown", "modifiers": k.mask, "key": k.main.key, "windowsVirtualKeyCode": k.main.vk}
	if k.main.code != "" {
		down["code"] = k.main.code
	}
	// 글자를 만드는 키는 수식키(Shift 제외) 없이 누를 때만 글자를 싣는다.
	if k.main.text != "" && k.mask&(modCtrl|modAlt|modMeta) == 0 {
		down["type"] = "keyDown"
		down["text"] = k.main.text
	}
	if k.command != "" {
		down["commands"] = []string{k.command}
	}
	if err := send(down); err != nil {
		return err
	}
	up := map[string]any{"type": "keyUp", "modifiers": k.mask, "key": k.main.key, "windowsVirtualKeyCode": k.main.vk}
	if k.main.code != "" {
		up["code"] = k.main.code
	}
	if err := send(up); err != nil {
		return err
	}
	for i := len(k.modifiers) - 1; i >= 0; i-- {
		m := k.modifiers[i]
		mask &^= modBit(m.key)
		if err := send(map[string]any{"type": "keyUp", "modifiers": mask, "key": m.key, "code": m.code, "windowsVirtualKeyCode": m.vk}); err != nil {
			return err
		}
	}
	return nil
}

func modBit(key string) int {
	switch key {
	case "Control":
		return modCtrl
	case "Alt":
		return modAlt
	case "Meta":
		return modMeta
	case "Shift":
		return modShift
	}
	return 0
}

type keyArgs struct {
	Tab string `json:"tab"`
	Key string `json:"key"`
}

func (s *Server) opKey(r *request) (any, error) {
	var a keyArgs
	if err := r.decode(&a); err != nil {
		return nil, err
	}
	combo, ok := parseKey(a.Key)
	if !ok {
		return nil, rpcErr(CodeBadRequest, "key %q is not a key name (examples: Enter, Tab, ArrowDown, Control+A, a)", a.Key)
	}
	b, err := s.browser()
	if err != nil {
		return nil, err
	}
	ts, err := s.resolveTab(r.ctx, b, a.Tab)
	if err != nil {
		return nil, err
	}
	if err := s.activate(r.ctx, b, ts); err != nil {
		return nil, err
	}
	if err := s.pressKey(r.ctx, b, ts, combo); err != nil {
		return nil, err
	}
	return map[string]string{"key": a.Key}, nil
}

type scrollArgs struct {
	Tab    string   `json:"tab"`
	Ref    string   `json:"ref"`
	X      *float64 `json:"x"`
	Y      *float64 `json:"y"`
	DeltaX float64  `json:"deltaX"`
	DeltaY float64  `json:"deltaY"`
}

func (s *Server) opScroll(r *request) (any, error) {
	var a scrollArgs
	if err := r.decode(&a); err != nil {
		return nil, err
	}
	if a.Ref == "" && a.DeltaX == 0 && a.DeltaY == 0 {
		return nil, rpcErr(CodeBadRequest, "give ref, or deltaX and deltaY")
	}
	if math.IsNaN(a.DeltaX) || math.IsInf(a.DeltaX, 0) || math.IsNaN(a.DeltaY) || math.IsInf(a.DeltaY, 0) ||
		math.Abs(a.DeltaX) > 1e5 || math.Abs(a.DeltaY) > 1e5 {
		return nil, rpcErr(CodeBadRequest, "deltaX and deltaY must be within 100000")
	}
	if (a.X == nil) != (a.Y == nil) {
		return nil, rpcErr(CodeBadRequest, "give both x and y together")
	}
	if a.X != nil && a.Y != nil {
		x, y := *a.X, *a.Y
		if math.IsNaN(x) || math.IsInf(x, 0) || math.IsNaN(y) || math.IsInf(y, 0) || x < 0 || y < 0 || x > 1e6 || y > 1e6 {
			return nil, rpcErr(CodeBadRequest, "x and y must be coordinates inside the page")
		}
	}
	b, err := s.browser()
	if err != nil {
		return nil, err
	}
	ts, err := s.resolveTab(r.ctx, b, a.Tab)
	if err != nil {
		return nil, err
	}
	if err := s.activate(r.ctx, b, ts); err != nil {
		return nil, err
	}
	if a.Ref != "" {
		node, err := parseRef(a.Ref)
		if err != nil {
			return nil, err
		}
		if err := b.tabs.callTab(r.ctx, ts, "DOM.scrollIntoViewIfNeeded", map[string]any{"backendNodeId": node}, nil); err != nil {
			return nil, err
		}
		return map[string]bool{"scrolled": true}, nil
	}
	x, y := 0.0, 0.0
	if a.X != nil && a.Y != nil {
		x, y = *a.X, *a.Y
	} else {
		var m struct {
			Visual struct {
				ClientWidth  float64 `json:"clientWidth"`
				ClientHeight float64 `json:"clientHeight"`
			} `json:"cssVisualViewport"`
		}
		if err := b.tabs.callTab(r.ctx, ts, "Page.getLayoutMetrics", nil, &m); err != nil {
			return nil, err
		}
		x, y = m.Visual.ClientWidth/2, m.Visual.ClientHeight/2
	}
	ev := map[string]any{"type": "mouseWheel", "x": x, "y": y, "deltaX": a.DeltaX, "deltaY": a.DeltaY}
	if err := b.tabs.callTab(r.ctx, ts, "Input.dispatchMouseEvent", ev, nil); err != nil {
		return nil, err
	}
	return map[string]bool{"scrolled": true}, nil
}
