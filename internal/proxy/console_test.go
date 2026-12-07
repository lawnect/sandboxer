package proxy

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/lawnect/sandboxer/internal/admin"
	"github.com/lawnect/sandboxer/internal/egress"
)

// consoleSession은 콘솔 API를 브라우저처럼 부르는 작은 도구다.
type consoleSession struct {
	t      *testing.T
	url    string
	cookie *http.Cookie
	csrf   string
}

func (c *consoleSession) call(method, path string, body any) (int, []byte) {
	c.t.Helper()
	var payload bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&payload).Encode(body); err != nil {
			c.t.Fatal(err)
		}
	}
	req, err := http.NewRequest(method, c.url+"/admin/api/v1"+path, &payload)
	if err != nil {
		c.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if method != http.MethodGet {
		req.Header.Set("Origin", c.url)
	}
	if c.cookie != nil {
		req.AddCookie(c.cookie)
		req.Header.Set("X-CSRF-Token", c.csrf)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer res.Body.Close()
	var out bytes.Buffer
	out.ReadFrom(res.Body)
	for _, cookie := range res.Cookies() {
		if cookie.Value != "" {
			c.cookie = cookie
		}
	}
	return res.StatusCode, out.Bytes()
}

// TestConsoleSavedNetworkSettingsReachTheLiveWispSession은 콘솔 API로 저장한 네트워크 설정이
// SQLite를 거쳐 같은 Holder를 읽는 Wisp 세션에 재시작 없이 적용되는지 처음부터 끝까지 본다.
func TestConsoleSavedNetworkSettingsReachTheLiveWispSession(t *testing.T) {
	proxy := startEchoProxy(t)
	holder := egress.NewHolder(nil)
	dataDir := filepath.Join(t.TempDir(), "data")
	fast := admin.PasswordParams{Time: 1, Memory: 8, Threads: 1}
	console, err := admin.New(context.Background(), admin.Config{
		Listen: "127.0.0.1:18090", DataDir: dataDir, ImageDir: t.TempDir(), Assets: fstest.MapFS{}, Egress: holder,
		Store: admin.Options{PasswordParams: &fast},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { console.Close() })
	server := httptest.NewServer(console)
	t.Cleanup(server.Close)

	code, err := os.ReadFile(filepath.Join(dataDir, admin.SetupCodeFile))
	if err != nil {
		t.Fatal(err)
	}
	c := &consoleSession{t: t, url: server.URL}
	const password = "correct horse battery"
	if status, body := c.call("POST", "/setup", map[string]string{"code": strings.TrimSpace(string(code)), "name": "owner", "password": password}); status != 201 {
		t.Fatalf("setup = %d %s", status, body)
	}
	status, body := c.call("POST", "/login", map[string]string{"name": "owner", "password": password})
	if status != 200 {
		t.Fatalf("login = %d %s", status, body)
	}
	var login struct {
		CSRFToken string `json:"csrfToken"`
	}
	json.Unmarshal(body, &login)
	c.csrf = login.CSRFToken

	save := func(settings map[string]any) {
		t.Helper()
		if status, body := c.call("PUT", "/network", settings); status != 200 {
			t.Fatalf("PUT /network = %d %s", status, body)
		}
	}
	const host = "203.0.113.5"
	save(map[string]any{
		"upstreamProxy":              map[string]any{"url": "http://" + proxy.addr, "username": "svc", "password": "s3cret"},
		"allowedPorts":               []int{80, 443},
		"maxConnectionsPerSession":   32,
		"maxNewConnectionsPerSecond": 1000,
	})
	client := dialWisp(t, holder)
	if got := client.connect(1, host, 443); got != 0 {
		t.Fatalf("stream with the saved proxy closed with %#x", got)
	}
	targets, auths := proxy.seen()
	wantAuth := "Basic " + base64.StdEncoding.EncodeToString([]byte("svc:s3cret"))
	if len(targets) != 1 || targets[0] != host+":443" || auths[0] != wantAuth {
		t.Fatalf("the upstream proxy saw %v %v, want the saved credentials", targets, auths)
	}
	if holder.Sessions() != 1 {
		t.Fatalf("open proxy sessions = %d", holder.Sessions())
	}

	// 같은 WebSocket 위에서 콘솔 설정만 바꾼다. 서버·세션 재시작 없음.
	save(map[string]any{
		"upstreamProxy": map[string]any{"url": "http://" + proxy.addr, "username": "svc"}, // 암호는 그대로 둔다
		"deniedCidrs":   []string{"203.0.113.0/24"}, "allowedPorts": []int{80, 443},
		"maxConnectionsPerSession": 32, "maxNewConnectionsPerSecond": 1000,
	})
	if got := client.connect(2, host, 443); got != 0x48 {
		t.Fatalf("denied range: closed with %#x, want blocked 0x48", got)
	}
	save(map[string]any{
		"upstreamProxy": map[string]any{"url": "http://" + proxy.addr, "username": "svc"}, "allowedPorts": []int{8080},
		"maxConnectionsPerSession": 32, "maxNewConnectionsPerSecond": 1000,
	})
	if got := client.connect(3, host, 443); got != 0x48 {
		t.Fatalf("port removed: closed with %#x, want blocked 0x48", got)
	}
	save(map[string]any{
		"upstreamProxy": map[string]any{"url": "http://" + proxy.addr, "username": "svc"}, "allowedPorts": []int{443},
		"maxConnectionsPerSession": 1, "maxNewConnectionsPerSecond": 1000,
	})
	if got := client.connect(4, host, 443); got != 0x49 {
		t.Fatalf("one connection per session: closed with %#x, want throttled 0x49", got)
	}
	// 상위 프록시를 끄고 한도를 풀면 그 설정이 곧바로 정책에 반영된다.
	save(map[string]any{"allowedPorts": []int{443}, "maxConnectionsPerSession": 32, "maxNewConnectionsPerSecond": 1000})
	if p := holder.Policy(); p.Upstream != nil || p.MaxStreams != 32 {
		t.Fatalf("the saved settings did not reach the live policy: %+v", p)
	}
}
