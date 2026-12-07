package guestagent

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
)

// countingPipe는 DevTools 파이프에 쓰인 바이트를 센다.
type countingPipe struct {
	mu sync.Mutex
	n  int
	b  bytes.Buffer
}

func (c *countingPipe) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.n += len(p)
	c.b.Write(p)
	return len(p), nil
}
func (c *countingPipe) Close() error { return nil }
func (c *countingPipe) written() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.n
}

type blockedReader struct{ done chan struct{} }

func (b blockedReader) Read([]byte) (int, error) { <-b.done; return 0, io.EOF }
func (b blockedReader) Close() error             { return nil }

// 쿠키·저장소·임의 스크립트·네트워크 관찰로 이어지는 메서드는 파이프에 한 바이트도 쓰이기 전에 거절된다.
func TestCDPGateRefusesCookieStorageAndScriptMethods(t *testing.T) {
	pipe := &countingPipe{}
	reader := blockedReader{done: make(chan struct{})}
	defer close(reader.done)
	c := newCDPConn(reader, pipe, NewLogger(io.Discard))
	refused := []string{
		"Network.getCookies", "Network.getAllCookies", "Network.setCookie", "Network.setCookies", "Network.deleteCookies",
		"Network.clearBrowserCookies", "Network.enable", "Network.getResponseBody", "Network.getRequestPostData",
		"Storage.getCookies", "Storage.setCookies", "Storage.clearCookies", "Storage.getStorageKeyForFrame",
		"Storage.clearDataForOrigin", "Storage.getUsageAndQuota", "Storage.trackIndexedDBForOrigin",
		"DOMStorage.enable", "DOMStorage.getDOMStorageItems", "DOMStorage.setDOMStorageItem",
		"IndexedDB.enable", "IndexedDB.requestData", "IndexedDB.requestDatabaseNames",
		"CacheStorage.requestCacheNames", "CacheStorage.requestCachedResponse",
		"Runtime.callFunctionOn", "Runtime.compileScript", "Runtime.runScript", "Runtime.enable", "Runtime.getProperties",
		"Page.addScriptToEvaluateOnNewDocument", "Page.setBypassCSP", "Page.captureSnapshot", "Page.printToPDF",
		"Page.setDownloadBehavior", "Browser.setDownloadBehavior", "Browser.grantPermissions", "Browser.close",
		"Fetch.enable", "Fetch.fulfillRequest", "Debugger.enable", "Debugger.evaluateOnCallFrame",
		"DOM.getDocument", "DOM.getOuterHTML", "DOM.setOuterHTML", "DOM.setFileInputFiles", "DOMSnapshot.captureSnapshot",
		"Emulation.setScriptExecutionDisabled", "Security.setIgnoreCertificateErrors", "Target.setAutoAttach",
		"Target.createBrowserContext", "Target.exposeDevToolsProtocol", "Target.sendMessageToTarget", "Extensions.loadUnpacked",
		"Input.dispatchDragEvent", "Input.setInterceptDrags", "Profiler.start", "HeapProfiler.takeHeapSnapshot",
		"SystemInfo.getInfo", "Memory.getDOMCounters", "IO.read", "Tracing.start", "Inspector.enable", "NoSuchDomain.method", "",
	}
	for _, method := range refused {
		_, err := c.call(context.Background(), "S", method, map[string]any{"expression": "document.cookie"})
		var denied *ErrCDPNotAllowed
		if !errors.As(err, &denied) {
			t.Errorf("%q must be refused as not allowed, got %v", method, err)
		}
	}
	if pipe.written() != 0 {
		t.Fatalf("%d bytes reached the DevTools pipe for refused methods", pipe.written())
	}
}

// 임의 식 실행은 고정 스크립트 하나만 허용하고, 위험한 이동·세션 방식은 매개변수 검사에서 거절한다.
func TestCDPGateChecksParameters(t *testing.T) {
	cases := []struct {
		method string
		params map[string]any
		ok     bool
	}{
		{"Runtime.evaluate", map[string]any{"expression": "document.visibilityState", "returnByValue": true}, true},
		{"Runtime.evaluate", map[string]any{"expression": "document.cookie"}, false},
		{"Runtime.evaluate", map[string]any{"expression": "document.visibilityState; document.cookie"}, false},
		{"Runtime.evaluate", map[string]any{"expression": "document.visibilityState", "awaitPromise": true}, false},
		{"Runtime.evaluate", map[string]any{"expression": "document.visibilityState", "includeCommandLineAPI": true}, false},
		{"Runtime.evaluate", map[string]any{"expression": "document.visibilityState", "contextId": 1}, false},
		{"Runtime.evaluate", nil, false},
		{"Page.navigate", map[string]any{"url": "https://example.com/"}, true},
		{"Page.navigate", map[string]any{"url": "file:///opt/sandboxer/share/start.html"}, true},
		{"Page.navigate", map[string]any{"url": "file:///tmp/x.html"}, false},
		{"Page.navigate", map[string]any{"url": "file:///opt/sandboxer/share/../etc/passwd"}, false},
		{"Page.navigate", map[string]any{"url": "file:///home/browser/.config/sandboxer-profile/Default/Cookies"}, false},
		{"Page.navigate", map[string]any{"url": "about:blank"}, true},
		{"Page.navigate", map[string]any{"url": "javascript:document.cookie"}, false},
		{"Page.navigate", map[string]any{"url": "JavaScript:alert(1)"}, false},
		{"Page.navigate", map[string]any{"url": "data:text/html,<script>1</script>"}, false},
		{"Page.navigate", map[string]any{"url": "chrome://settings"}, false},
		{"Page.navigate", map[string]any{"url": "devtools://devtools/bundled/inspector.html"}, false},
		{"Page.navigate", map[string]any{"url": "view-source:https://example.com"}, false},
		{"Page.navigate", map[string]any{"url": "blob:https://example.com/x"}, false},
		{"Page.navigate", map[string]any{"url": "https://example.com/", "referrer": "x"}, false},
		{"Page.navigate", map[string]any{}, false},
		{"Target.createTarget", map[string]any{"url": "chrome://version"}, false},
		{"Target.createTarget", map[string]any{"url": 123}, false},
		{"Target.createTarget", map[string]any{"url": "about:blank"}, true},
		{"Target.createTarget", map[string]any{"url": "about:blank", "browserContextId": "x"}, false},
		{"Target.attachToTarget", map[string]any{"targetId": "T", "flatten": true}, true},
		{"Target.attachToTarget", map[string]any{"targetId": "T"}, false},
		{"Input.insertText", map[string]any{"text": "가"}, true},
	}
	for _, c := range cases {
		err := checkAllowed(c.method, c.params)
		if (err == nil) != c.ok {
			t.Errorf("%s %v: allowed=%v, want %v (%v)", c.method, c.params, err == nil, c.ok, err)
		}
	}
}

func TestCDPAllowlistIsSmallAndFree(t *testing.T) {
	for method := range cdpAllowed {
		domain, _, _ := strings.Cut(method, ".")
		switch domain {
		case "Network", "Storage", "DOMStorage", "IndexedDB", "CacheStorage", "Fetch", "Debugger", "Security", "Extensions":
			t.Errorf("the allowlist must not hold %s", method)
		}
	}
	if _, ok := cdpAllowed["Runtime.evaluate"]; !ok {
		t.Fatal("the fixed visibility script needs Runtime.evaluate")
	}
	if cdpAllowed["Runtime.evaluate"] == nil {
		t.Fatal("Runtime.evaluate must have a parameter check")
	}
}

func TestCheckURL(t *testing.T) {
	for _, ok := range []string{"http://a.example/", "https://a.example/x?y=1#z", "file:///opt/sandboxer/share/start.html", "about:blank", "HTTP://A.example"} {
		if err := checkURL(ok); err != nil {
			t.Errorf("%q must pass: %v", ok, err)
		}
	}
	for _, bad := range []string{
		"", "javascript:1", "data:text/html,x", "chrome://settings", "devtools://x", "ftp://x",
		"view-source:http://x", "blob:x", "filesystem:http://x", "no-scheme",
		"file:///tmp/a.html", "file:///opt/sandboxer/share/", "file:///opt/sandboxer/share/../etc/passwd",
		"file:///opt/sandboxer/share/%2e%2e/etc/passwd", "file://localhost/opt/sandboxer/share/start.html",
		"file:///opt/sandboxer/share/start.html?x=1", "http://x/\nHost: y", strings.Repeat("a", 9000),
	} {
		if err := checkURL(bad); err == nil {
			t.Errorf("%q must be refused", bad)
		}
	}
}
