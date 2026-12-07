package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/lawnect/sandboxer/internal/egress"
)

// apiFixture는 시험용 데이터 폴더 위에 콘솔을 띄우고 브라우저처럼 요청을 보내는 도구다.
type apiFixture struct {
	t       *testing.T
	store   *testStore
	console *Console
	server  *httptest.Server
	holder  *egress.Holder
	runner  *fakeRunner
	images  string
}

func newAPI(t *testing.T) *apiFixture {
	t.Helper()
	store := newTestStore(t)
	images := newImageDir(t, "sample").dir
	holder := egress.NewHolder(nil)
	runner := newFakeRunner("hello from the build\n")
	assets := fstest.MapFS{
		"admin/index.html": {Data: []byte("<!doctype html><title>console</title>")},
		"assets/app-1.js":  {Data: []byte("console.log(1)")},
		"secret.txt":       {Data: []byte("not served")},
	}
	console, err := newConsole(context.Background(), store.Store, Config{
		Listen: "127.0.0.1:18090", DataDir: store.dir, ImageDir: images, Assets: assets, Egress: holder,
		AllowedHosts: []string{"console.example.com"},
		Builder:      BuilderConfig{Mode: "docker", RepoDir: "/src", Runner: runner, Preflight: func() error { return nil }},
	})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(console)
	t.Cleanup(func() { server.Close(); console.builder.Close() })
	return &apiFixture{t: t, store: store, console: console, server: server, holder: holder, runner: runner, images: images}
}

// client는 쿠키와 CSRF 토큰을 들고 다니는 브라우저 한 대다.
type client struct {
	f      *apiFixture
	cookie *http.Cookie
	csrf   string
	ip     string
}

func (f *apiFixture) browser() *client { return &client{f: f} }

type reply struct {
	Status int
	Header http.Header
	Body   []byte
	JSON   map[string]any
}

func (r reply) String() string { return string(r.Body) }

type opts struct {
	noOrigin  bool
	origin    string
	noCSRF    bool
	csrf      string
	host      string
	noCookie  bool
	rawBody   string
	media     string
	extra     http.Header
	fetchSite string
}

func (c *client) do(method, path string, body any, o ...opts) reply {
	c.f.t.Helper()
	var opt opts
	if len(o) > 0 {
		opt = o[0]
	}
	var reader io.Reader
	if opt.rawBody != "" {
		reader = strings.NewReader(opt.rawBody)
	} else if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			c.f.t.Fatal(err)
		}
		reader = bytes.NewReader(data)
	}
	req, err := http.NewRequest(method, c.f.server.URL+path, reader)
	if err != nil {
		c.f.t.Fatal(err)
	}
	if reader != nil {
		media := "application/json"
		if opt.media != "" {
			media = opt.media
		}
		req.Header.Set("Content-Type", media)
	}
	if method != http.MethodGet && method != http.MethodHead && !opt.noOrigin {
		origin := c.f.server.URL
		if opt.origin != "" {
			origin = opt.origin
		}
		req.Header.Set("Origin", origin)
	}
	if opt.fetchSite != "" {
		req.Header.Set("Sec-Fetch-Site", opt.fetchSite)
	}
	if c.cookie != nil && !opt.noCookie {
		req.AddCookie(c.cookie)
	}
	if c.csrf != "" && !opt.noCSRF {
		req.Header.Set("X-CSRF-Token", c.csrf)
	}
	if opt.csrf != "" {
		req.Header.Set("X-CSRF-Token", opt.csrf)
	}
	if opt.host != "" {
		req.Host = opt.host
	}
	for k, v := range opt.extra {
		req.Header[k] = v
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		c.f.t.Fatal(err)
	}
	defer res.Body.Close()
	data, _ := io.ReadAll(res.Body)
	out := reply{Status: res.StatusCode, Header: res.Header, Body: data}
	if strings.HasPrefix(res.Header.Get("Content-Type"), "application/json") {
		json.Unmarshal(data, &out.JSON)
	}
	return out
}

func (c *client) api(method, path string, body any, o ...opts) reply {
	return c.do(method, apiPrefix+path, body, o...)
}

func (c *client) mustAPI(method, path string, body any, want int) reply {
	c.f.t.Helper()
	r := c.api(method, path, body)
	if r.Status != want {
		c.f.t.Fatalf("%s %s = %d %s, want %d", method, path, r.Status, r.Body, want)
	}
	return r
}

func (f *apiFixture) setupCode() string {
	f.t.Helper()
	return readFile(f.t, f.store.dir+"/"+SetupCodeFile)
}

// signIn은 첫 관리자를 만들고 로그인한다.
func (c *client) setupAndSignIn(name, password string) {
	c.f.t.Helper()
	c.mustAPI("POST", "/setup", map[string]string{"code": c.f.setupCode(), "name": name, "password": password}, 201)
	c.signIn(name, password)
}

func (c *client) signIn(name, password string) {
	c.f.t.Helper()
	r := c.mustAPI("POST", "/login", map[string]string{"name": name, "password": password}, 200)
	for _, cookie := range (&http.Response{Header: r.Header}).Cookies() {
		if cookie.Name == sessionCookie {
			c.cookie = cookie
		}
	}
	if c.cookie == nil {
		c.f.t.Fatal("no session cookie after sign-in")
	}
	c.csrf, _ = r.JSON["csrfToken"].(string)
	if c.csrf == "" {
		c.f.t.Fatal("no CSRF token after sign-in")
	}
}

func errorCode(r reply) string {
	e, _ := r.JSON["error"].(map[string]any)
	code, _ := e["code"].(string)
	reason, _ := e["reason"].(string)
	if reason != "" {
		return code + "/" + reason
	}
	return code
}

func TestEveryProtectedRouteRefusesAnonymousStaleAndForgedRequests(t *testing.T) {
	f := newAPI(t)
	c := f.browser()
	c.setupAndSignIn("owner", testPassword)
	good := c.cookie
	goodCSRF := c.csrf

	var protected, public int
	for _, route := range f.console.patterns {
		method, path, _ := strings.Cut(route.pattern, " ")
		path = strings.NewReplacer("{id}", "x", "{kid}", "y").Replace(path)
		mutating := method != "GET"
		if !route.auth {
			public++
			continue
		}
		protected++
		var body any
		if mutating {
			body = map[string]any{}
		}
		anon := f.browser()
		// 로그인 없음
		if r := anon.api(method, path, body); r.Status != 401 || errorCode(r) != "unauthenticated" {
			t.Errorf("%s: anonymous = %d %s", route.pattern, r.Status, r.Body)
		}
		// 엉뚱한 쿠키
		forged := f.browser()
		forged.cookie = &http.Cookie{Name: sessionCookie, Value: "forged-token"}
		if r := forged.api(method, path, body); r.Status != 401 {
			t.Errorf("%s: forged cookie = %d", route.pattern, r.Status)
		}
		if !mutating {
			continue
		}
		withSession := f.browser()
		withSession.cookie, withSession.csrf = good, goodCSRF
		// CSRF 토큰 없음·틀림
		if r := withSession.api(method, path, body, opts{noCSRF: true}); r.Status != 403 || errorCode(r) != "csrf" {
			t.Errorf("%s: no CSRF token = %d %s", route.pattern, r.Status, r.Body)
		}
		if r := withSession.api(method, path, body, opts{csrf: "wrong-token-value-wrong-token-value"}); r.Status != 403 || errorCode(r) != "csrf" {
			t.Errorf("%s: wrong CSRF token = %d %s", route.pattern, r.Status, r.Body)
		}
		// 다른 출처에서 온 요청·Origin 없는 요청
		if r := withSession.api(method, path, body, opts{origin: "https://evil.example"}); r.Status != 403 || errorCode(r) != "forbidden_origin" {
			t.Errorf("%s: foreign origin = %d %s", route.pattern, r.Status, r.Body)
		}
		if r := withSession.api(method, path, body, opts{noOrigin: true}); r.Status != 403 {
			t.Errorf("%s: missing origin = %d", route.pattern, r.Status)
		}
		if r := withSession.api(method, path, body, opts{fetchSite: "cross-site"}); r.Status != 403 {
			t.Errorf("%s: cross-site fetch = %d", route.pattern, r.Status)
		}
	}
	if protected < 24 || public != 5 {
		t.Fatalf("route table: %d protected, %d public — the test is not covering the API", protected, public)
	}
	// 로그인한 세션이 이 훑기 때문에 상한 없이 망가지지 않았다.
	if r := c.api("GET", "/session", nil); r.Status != 200 {
		t.Fatalf("session after the sweep = %d", r.Status)
	}
}

func TestPublicMutationsStillCheckOriginAndMediaType(t *testing.T) {
	f := newAPI(t)
	c := f.browser()
	for _, path := range []string{"/setup", "/login"} {
		body := map[string]string{"name": "x", "password": "y", "code": "z"}
		if r := c.api("POST", path, body, opts{origin: "https://evil.example"}); r.Status != 403 || errorCode(r) != "forbidden_origin" {
			t.Errorf("%s from a foreign origin = %d %s", path, r.Status, r.Body)
		}
		if r := c.api("POST", path, body, opts{noOrigin: true}); r.Status != 403 {
			t.Errorf("%s without Origin = %d", path, r.Status)
		}
		if r := c.api("POST", path, nil, opts{rawBody: "name=x&password=y", media: "application/x-www-form-urlencoded"}); r.Status != 415 {
			t.Errorf("%s with a form body = %d, want 415", path, r.Status)
		}
	}
	// 폼 제출·텍스트로 위장한 JSON
	if r := c.api("POST", "/login", nil, opts{rawBody: `{"name":"a","password":"b"}`, media: "text/plain"}); r.Status != 415 {
		t.Errorf("text/plain JSON = %d, want 415", r.Status)
	}
}

func TestRequestBodyHandling(t *testing.T) {
	f := newAPI(t)
	c := f.browser()
	c.setupAndSignIn("owner", testPassword)
	for name, c2 := range map[string]struct {
		raw    string
		status int
	}{
		"unknown field": {`{"name":"x","password":"yyyyyyyyyyyyyyyy","admin":true}`, 400},
		"trailing data": {`{"name":"x","password":"yyyyyyyyyyyyyyyy"} {"x":1}`, 400},
		"not json":      {`name=x`, 400},
		"empty body":    {``, 400},
		"wrong type":    {`{"name":5,"password":"yyyyyyyyyyyyyyyy"}`, 400},
		"too large":     {`{"name":"` + strings.Repeat("a", maxBodyBytes+10) + `"}`, 413},
	} {
		raw := c2.raw
		if raw == "" {
			raw = " "
		}
		r := c.api("POST", "/admins", nil, opts{rawBody: raw, csrf: c.csrf})
		if r.Status != c2.status {
			t.Errorf("%s: status = %d %s, want %d", name, r.Status, r.Body, c2.status)
		}
	}
}

func TestHostHeaderMustBeAKnownName(t *testing.T) {
	f := newAPI(t)
	c := f.browser()
	for _, host := range []string{"evil.example", "evil.example:18090", "127.0.0.1.evil.example"} {
		if r := c.do("GET", apiPrefix+"/setup-state", nil, opts{host: host}); r.Status != 403 {
			t.Errorf("Host %q = %d, want 403 (DNS rebinding)", host, r.Status)
		}
		if r := c.do("GET", "/", nil, opts{host: host}); r.Status != 403 {
			t.Errorf("screen with Host %q = %d, want 403", host, r.Status)
		}
	}
	for _, host := range []string{"localhost:18090", "127.0.0.1", "console.example.com", "Console.Example.COM:8443", "[::1]:18090"} {
		if r := c.do("GET", apiPrefix+"/setup-state", nil, opts{host: host}); r.Status != 200 {
			t.Errorf("Host %q = %d, want 200", host, r.Status)
		}
	}
}

func TestSecurityHeadersOnEveryResponse(t *testing.T) {
	f := newAPI(t)
	c := f.browser()
	for _, path := range []string{"/", "/hosts", "/ko/network", "/assets/app-1.js", apiPrefix + "/setup-state", "/missing.txt"} {
		r := c.do("GET", path, nil)
		csp := r.Header.Get("Content-Security-Policy")
		for _, want := range []string{"default-src 'none'", "script-src 'self'", "style-src 'self'", "frame-ancestors 'none'", "require-trusted-types-for 'script'"} {
			if !strings.Contains(csp, want) {
				t.Errorf("%s: CSP lacks %q: %s", path, want, csp)
			}
		}
		if strings.Contains(csp, "unsafe-inline") || strings.Contains(csp, "unsafe-eval") {
			t.Errorf("%s: CSP allows inline code: %s", path, csp)
		}
		for header, want := range map[string]string{"X-Content-Type-Options": "nosniff", "Referrer-Policy": "no-referrer", "X-Frame-Options": "DENY"} {
			if got := r.Header.Get(header); got != want {
				t.Errorf("%s: %s = %q, want %q", path, header, got, want)
			}
		}
	}
	if cache := c.api("GET", "/setup-state", nil).Header.Get("Cache-Control"); cache != "no-store" {
		t.Errorf("API Cache-Control = %q", cache)
	}
}

func TestScreenServing(t *testing.T) {
	f := newAPI(t)
	c := f.browser()
	for _, path := range []string{"/", "/hosts", "/hosts/docs-site", "/ko", "/ko/network", "/audit"} {
		r := c.do("GET", path, nil)
		if r.Status != 200 || !strings.Contains(r.String(), "<title>console</title>") || r.Header.Get("Cache-Control") != "no-store" {
			t.Errorf("%s = %d %q (%s)", path, r.Status, r.Body, r.Header.Get("Cache-Control"))
		}
	}
	r := c.do("GET", "/assets/app-1.js", nil)
	if r.Status != 200 || r.String() != "console.log(1)" || !strings.Contains(r.Header.Get("Cache-Control"), "immutable") {
		t.Errorf("asset = %d %q %s", r.Status, r.Body, r.Header.Get("Cache-Control"))
	}
	for _, path := range []string{"/assets/missing.js", "/assets/", "/secret.txt", "/../secret.txt", "/assets/../secret.txt", "/admin/index.html"} {
		if r := c.do("GET", path, nil); r.Status == 200 && !strings.Contains(r.String(), "<title>console</title>") {
			t.Errorf("%s served %q", path, r.Body)
		} else if strings.HasPrefix(path, "/assets/") && r.Status != 404 {
			t.Errorf("%s = %d, want 404", path, r.Status)
		}
	}
	if r := c.do("GET", "/secret.txt", nil); r.Status != 404 {
		t.Errorf("a file outside assets/ = %d, want 404", r.Status)
	}
	if r := c.do("POST", "/hosts", nil, opts{rawBody: "{}"}); r.Status != 405 {
		t.Errorf("POST on a screen = %d, want 405", r.Status)
	}
}

func TestFirstRunSetupThroughTheAPI(t *testing.T) {
	f := newAPI(t)
	c := f.browser()
	r := c.mustAPI("GET", "/setup-state", nil, 200)
	if r.JSON["setupRequired"] != true {
		t.Fatalf("setup-state = %s", r.Body)
	}
	code := f.setupCode()
	if r := c.api("POST", "/setup", map[string]string{"code": "WRONG", "name": "owner", "password": testPassword}); r.Status != 403 || errorCode(r) != "invalid_setup_code/wrong_code" {
		t.Fatalf("wrong code = %d %s", r.Status, r.Body)
	}
	c.mustAPI("POST", "/setup", map[string]string{"code": code, "name": "owner", "password": testPassword}, 201)
	// 같은 코드는 다시 쓸 수 없다.
	if r := c.api("POST", "/setup", map[string]string{"code": code, "name": "again", "password": testPassword}); r.Status != 409 || errorCode(r) != "conflict/setup_done" {
		t.Fatalf("second setup = %d %s", r.Status, r.Body)
	}
	if r := c.mustAPI("GET", "/setup-state", nil, 200); r.JSON["setupRequired"] != false {
		t.Fatalf("setup-state after setup = %s", r.Body)
	}
	// 만든 계정으로 로그인하고, 응답에 암호 해시가 없다.
	c.signIn("owner", testPassword)
	r = c.mustAPI("GET", "/admins", nil, 200)
	if strings.Contains(r.String(), "argon2") || strings.Contains(r.String(), "password") {
		t.Fatalf("admins response exposes credentials: %s", r.Body)
	}
}

func TestSessionCookieAttributes(t *testing.T) {
	f := newAPI(t)
	c := f.browser()
	c.setupAndSignIn("owner", testPassword)
	cookie := c.cookie
	if !cookie.HttpOnly || cookie.SameSite != http.SameSiteStrictMode || cookie.Path != "/" || cookie.Secure {
		t.Fatalf("plain HTTP cookie = %+v", cookie)
	}
	if cookie.Expires.IsZero() || !cookie.Expires.After(time.Now()) {
		t.Fatalf("cookie expiry = %v", cookie.Expires)
	}
	// 같은 기계의 TLS 종단 프록시를 거치면 Secure가 붙고, HTTPS 요청에 http:// Origin은 거부된다.
	if badOrigin := f.browser().api("POST", "/login", map[string]string{"name": "owner", "password": testPassword},
		opts{extra: http.Header{"X-Forwarded-Proto": {"https"}}}); badOrigin.Status != 403 || errorCode(badOrigin) != "forbidden_origin" {
		t.Fatalf("http origin over https = %d %s", badOrigin.Status, badOrigin.Body)
	}
	r := f.browser().api("POST", "/login", map[string]string{"name": "owner", "password": testPassword},
		opts{origin: strings.Replace(f.server.URL, "http://", "https://", 1), extra: http.Header{"X-Forwarded-Proto": {"https"}}})
	var secure bool
	for _, ck := range (&http.Response{Header: r.Header}).Cookies() {
		secure = ck.Name == sessionCookie && ck.Secure && ck.HttpOnly && ck.SameSite == http.SameSiteStrictMode
	}
	if !secure {
		t.Fatalf("cookie behind TLS = %v", r.Header["Set-Cookie"])
	}
	// 로그아웃은 쿠키를 지우고 세션을 끝낸다.
	out := c.mustAPI("POST", "/logout", nil, 204)
	cleared := false
	for _, ck := range (&http.Response{Header: out.Header}).Cookies() {
		cleared = ck.Name == sessionCookie && ck.MaxAge < 0
	}
	if !cleared {
		t.Fatalf("logout did not clear the cookie: %v", out.Header["Set-Cookie"])
	}
	if r := c.api("GET", "/session", nil); r.Status != 401 {
		t.Fatalf("session after logout = %d", r.Status)
	}
}

func TestExpiredAndIdleSessionsAreRefusedOverHTTP(t *testing.T) {
	f := newAPI(t)
	c := f.browser()
	c.setupAndSignIn("owner", testPassword)
	c.mustAPI("GET", "/session", nil, 200)
	f.store.clock.Advance(f.store.idle + time.Minute)
	r := c.api("GET", "/hosts", nil)
	if r.Status != 401 || errorCode(r) != "unauthenticated" {
		t.Fatalf("idle session = %d %s", r.Status, r.Body)
	}
	cleared := false
	for _, ck := range (&http.Response{Header: r.Header}).Cookies() {
		cleared = ck.Name == sessionCookie && ck.MaxAge < 0
	}
	if !cleared {
		t.Error("an expired session's cookie was not cleared")
	}
	// 다시 로그인하면 새 토큰이 나온다.
	oldCSRF := c.csrf
	c.signIn("owner", testPassword)
	if c.csrf == oldCSRF {
		t.Error("the CSRF token was reused across sessions")
	}
	c.mustAPI("GET", "/hosts", nil, 200)
}

func TestLoginRateLimitOverHTTPAndFailureReasonsAreLogged(t *testing.T) {
	logs := captureLogs(t)
	f := newAPI(t)
	c := f.browser()
	c.setupAndSignIn("owner", testPassword)
	anon := f.browser()
	var last reply
	for i := 0; i < ipLimit+1; i++ {
		last = anon.api("POST", "/login", map[string]string{"name": "owner", "password": "wrong password 1"})
	}
	if last.Status != 429 || errorCode(last) != "rate_limited" || last.Header.Get("Retry-After") == "" {
		t.Fatalf("after %d failures = %d %s (Retry-After %q)", ipLimit+1, last.Status, last.Body, last.Header.Get("Retry-After"))
	}
	// 응답에는 일반 문구만 있고, 실제 원인은 서버 로그에 있다.
	if strings.Contains(last.String(), "wrong_password") {
		t.Errorf("the response leaks the internal reason: %s", last.Body)
	}
	for _, want := range []string{"sign-in refused (wrong_password)", "admin API request refused", "status=401", "status=429"} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("logs lack %q:\n%s", want, logs.String())
		}
	}
	if strings.Contains(logs.String(), "wrong password 1") || strings.Contains(logs.String(), testPassword) {
		t.Error("a password appears in the logs")
	}
}

func TestHostsThroughTheAPI(t *testing.T) {
	f := newAPI(t)
	c := f.browser()
	c.setupAndSignIn("owner", testPassword)
	body := map[string]any{
		"id": "docs-site", "name": "Docs site", "origins": []string{"https://docs.example.com"},
		"authorizeUrl": "https://docs.example.com/a", "websocketUrl": "wss://docs.example.com/w",
		"keys": []map[string]string{{"kid": "k1", "publicKey": edJWK(t, nil)}},
	}
	created := c.mustAPI("POST", "/hosts", body, 201)
	if created.JSON["id"] != "docs-site" || created.JSON["enabled"] != true {
		t.Fatalf("created = %s", created.Body)
	}
	if r := c.api("POST", "/hosts", body); r.Status != 409 || errorCode(r) != "conflict/host_id_taken" {
		t.Fatalf("duplicate = %d %s", r.Status, r.Body)
	}
	bad := map[string]any{"id": "x", "name": "X", "origins": []string{"http://insecure.example"}}
	if r := c.api("POST", "/hosts", bad); r.Status != 422 || r.JSON["error"].(map[string]any)["field"] != "origins[0]" {
		t.Fatalf("validation = %d %s", r.Status, r.Body)
	}
	list := c.mustAPI("GET", "/hosts", nil, 200)
	if hosts := list.JSON["hosts"].([]any); len(hosts) != 1 {
		t.Fatalf("list = %s", list.Body)
	}
	c.mustAPI("PUT", "/hosts/docs-site", map[string]any{"name": "Docs", "origins": []string{"https://docs.example.com", "https://beta.example.com"}, "authorizeUrl": "https://docs.example.com/a", "websocketUrl": "wss://docs.example.com/w", "enabled": false}, 200)
	added := c.mustAPI("POST", "/hosts/docs-site/keys", map[string]string{"kid": "k2", "publicKey": esJWK(t, nil)}, 201)
	if len(added.JSON["keys"].([]any)) != 2 {
		t.Fatalf("keys = %s", added.Body)
	}
	if r := c.api("POST", "/hosts/docs-site/keys", map[string]string{"kid": "k2", "publicKey": esJWK(t, nil)}); r.Status != 409 || errorCode(r) != "conflict/kid_taken" {
		t.Fatalf("duplicate kid = %d %s", r.Status, r.Body)
	}
	c.mustAPI("DELETE", "/hosts/docs-site/keys/k1", nil, 200)
	if r := c.api("DELETE", "/hosts/docs-site/keys/k1", nil); r.Status != 404 {
		t.Fatalf("remove twice = %d", r.Status)
	}
	if r := c.api("GET", "/hosts/missing", nil); r.Status != 404 || errorCode(r) != "not_found" {
		t.Fatalf("missing host = %d %s", r.Status, r.Body)
	}
	c.mustAPI("DELETE", "/hosts/docs-site", nil, 204)
	if hosts := c.mustAPI("GET", "/hosts", nil, 200).JSON["hosts"].([]any); len(hosts) != 0 {
		t.Fatalf("hosts after delete = %v", hosts)
	}
	audit := c.mustAPI("GET", "/audit?category=host.&limit=50", nil, 200)
	if audit.JSON["total"].(float64) != 5 { // create, update, key_add, key_remove, delete (거절된 요청은 기록하지 않는다)
		t.Fatalf("audit = %s", audit.Body)
	}
}

func TestSavedNetworkSettingsReachTheLivePolicyWithoutARestart(t *testing.T) {
	f := newAPI(t)
	c := f.browser()
	c.setupAndSignIn("owner", testPassword)
	const secret = "proxy-pass-W0rd!"
	// 저장 전: 콘솔이 뜰 때 올린 기본 정책
	if p := f.holder.Policy(); !p.AllowsPort(443) || p.AllowsPort(8443) || p.Upstream != nil || p.MaxStreams != 32 {
		t.Fatalf("initial policy = %+v", p)
	}
	put := c.mustAPI("PUT", "/network", map[string]any{
		"upstreamProxy":              map[string]any{"url": "http://proxy.example:3128", "username": "svc", "password": secret},
		"deniedCidrs":                []string{"203.0.113.0/24"},
		"allowedPorts":               []int{80, 443, 8443},
		"maxConnectionsPerSession":   4,
		"maxNewConnectionsPerSecond": 9,
	}, 200)
	if strings.Contains(put.String(), secret) {
		t.Fatalf("the response exposes the password: %s", put.Body)
	}
	p := f.holder.Policy()
	if !p.AllowsPort(8443) || p.MaxStreams != 4 || p.NewPerSecond != 9 || len(p.Deny) != 1 || p.Upstream == nil || p.Upstream.Address != "proxy.example:3128" || p.Upstream.Username != "svc" || p.Upstream.Password != secret {
		t.Fatalf("policy after PUT = %+v (upstream %+v)", p, p.Upstream)
	}
	// 읽기 응답에도 암호는 없고 설정 여부만 있다.
	for _, path := range []string{"/network", "/overview", "/audit?limit=200", "/images"} {
		r := c.mustAPI("GET", path, nil, 200)
		if strings.Contains(r.String(), secret) {
			t.Errorf("GET %s exposes the password", path)
		}
	}
	got := c.mustAPI("GET", "/network", nil, 200)
	proxy := got.JSON["upstreamProxy"].(map[string]any)
	if proxy["passwordSet"] != true || proxy["password"] != nil {
		t.Fatalf("proxy = %v", proxy)
	}
	// 거절된 저장은 정책을 바꾸지 않는다.
	if r := c.api("PUT", "/network", map[string]any{"allowedPorts": []int{25}, "maxConnectionsPerSession": 1, "maxNewConnectionsPerSecond": 1}); r.Status != 422 {
		t.Fatalf("invalid save = %d %s", r.Status, r.Body)
	}
	if f.holder.Policy().MaxStreams != 4 {
		t.Fatal("a refused save changed the live policy")
	}
	// 프록시를 끄면 곧바로 직접 연결로 돌아간다.
	c.mustAPI("PUT", "/network", map[string]any{"allowedPorts": []int{80, 443}, "maxConnectionsPerSession": 32, "maxNewConnectionsPerSecond": 50}, 200)
	if p := f.holder.Policy(); p.Upstream != nil || p.AllowsPort(8443) || p.MaxStreams != 32 {
		t.Fatalf("policy after turning the proxy off = %+v", p)
	}
}

func TestStartupLoadsTheSavedNetworkPolicy(t *testing.T) {
	f := newAPI(t)
	c := f.browser()
	c.setupAndSignIn("owner", testPassword)
	c.mustAPI("PUT", "/network", map[string]any{"allowedPorts": []int{80, 443, 9000}, "maxConnectionsPerSession": 7, "maxNewConnectionsPerSecond": 11}, 200)
	// 같은 데이터 폴더로 다시 만든 콘솔(= 서버 재시작)은 저장된 값을 정책으로 올린다.
	f.console.builder.Close()
	f.store.Close()
	reopened := openTestStore(t, f.store.dir, f.store.clock)
	holder := egress.NewHolder(nil)
	if _, err := newConsole(context.Background(), reopened.Store, Config{Listen: "127.0.0.1:18090", ImageDir: f.images, Assets: fstest.MapFS{}, Egress: holder}); err != nil {
		t.Fatal(err)
	}
	if p := holder.Policy(); !p.AllowsPort(9000) || p.MaxStreams != 7 || p.NewPerSecond != 11 {
		t.Fatalf("policy after restart = %+v", p)
	}
}

func TestSoftwareThroughTheAPI(t *testing.T) {
	f := newAPI(t)
	// 이미지가 만들어진 시각은 파일의 실제 수정 시각이고 목록 저장 시각은 가짜 시계다.
	// 이미지를 가짜 시계보다 앞에 만든 것으로 맞춰야 실제 날짜와 상관없이 "저장 뒤 다시 만들지 않음"이 된다.
	built := f.store.clock.Now().Add(-time.Hour)
	if err := os.Chtimes(filepath.Join(f.images, "guest-1.2.3.erofs"), built, built); err != nil {
		t.Fatal(err)
	}
	c := f.browser()
	c.setupAndSignIn("owner", testPassword)
	r := c.mustAPI("PUT", "/software", map[string]any{"debian": []string{"jq"}, "pip": []string{"requests==2.32.3"}, "npm": []string{"left-pad"}}, 200)
	if r.JSON["debian"].([]any)[0] != "jq" {
		t.Fatalf("saved = %s", r.Body)
	}
	if got := c.mustAPI("GET", "/software", nil, 200); got.JSON["npm"].([]any)[0] != "left-pad" {
		t.Fatalf("read back = %s", got.Body)
	}
	if r := c.api("PUT", "/software", map[string]any{"debian": []string{"--option=1"}}); r.Status != 422 || r.JSON["error"].(map[string]any)["field"] != "debian[0]" {
		t.Fatalf("unsafe name = %d %s", r.Status, r.Body)
	}
	// 이미지 목록은 저장 뒤 아직 다시 만들지 않았음을 알려 준다.
	images := c.mustAPI("GET", "/images", nil, 200)
	if images.JSON["softwareChangedSinceBuild"] != true {
		t.Fatalf("images = %s", images.Body)
	}
}

func TestImagesAndBuildThroughTheAPI(t *testing.T) {
	f := newAPI(t)
	c := f.browser()
	c.setupAndSignIn("owner", testPassword)
	list := c.mustAPI("GET", "/images", nil, 200)
	images := list.JSON["images"].([]any)
	first := images[0].(map[string]any)
	if len(images) != 2 || first["current"] != true || first["packageCount"].(float64) != 3 || first["sources"].(map[string]any)["state"] != "sample" {
		t.Fatalf("images = %s", list.Body)
	}
	if list.JSON["builder"].(map[string]any)["enabled"] != true {
		t.Fatalf("builder = %v", list.JSON["builder"])
	}
	// 개요
	overview := c.mustAPI("GET", "/overview", nil, 200)
	if overview.JSON["image"].(map[string]any)["version"] != "1.2.3" || overview.JSON["hosts"].(map[string]any)["total"].(float64) != 0 || overview.JSON["builderEnabled"] != true {
		t.Fatalf("overview = %s", overview.Body)
	}

	started := c.mustAPI("POST", "/images/build", map[string]any{"level": 7}, 202)
	if started.JSON["state"] != "running" || started.JSON["level"].(float64) != 7 {
		t.Fatalf("started = %s", started.Body)
	}
	<-f.runner.started
	if r := c.api("POST", "/images/build", nil); r.Status != 409 || errorCode(r) != "conflict/build_running" {
		t.Fatalf("second build = %d %s", r.Status, r.Body)
	}
	waitFor(t, "build log", func() bool {
		st := c.mustAPI("GET", "/images/build", nil, 200)
		return strings.Contains(st.String(), "hello from the build")
	})
	f.runner.release <- nil
	waitFor(t, "build result", func() bool {
		st := c.mustAPI("GET", "/images/build", nil, 200)
		return st.JSON["running"] == false && st.JSON["current"].(map[string]any)["state"] == "succeeded"
	})
	if r := c.api("POST", "/images/build", map[string]any{"level": 99}); r.Status != 422 {
		t.Fatalf("level 99 = %d", r.Status)
	}
}

func TestBuildIsUnavailableWithoutTheDockerBuilder(t *testing.T) {
	store := newTestStore(t)
	console, err := newConsole(context.Background(), store.Store, Config{Listen: "127.0.0.1:18090", ImageDir: newImageDir(t, "none").dir, Assets: fstest.MapFS{}})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(console)
	defer server.Close()
	f := &apiFixture{t: t, store: store, console: console, server: server}
	c := f.browser()
	c.setupAndSignIn("owner", testPassword)
	if r := c.api("POST", "/images/build", nil); r.Status != 409 || errorCode(r) != "conflict/builder_off" {
		t.Fatalf("build without a builder = %d %s", r.Status, r.Body)
	}
	if st := c.mustAPI("GET", "/images/build", nil, 200); st.JSON["enabled"] != false {
		t.Fatalf("status = %s", st.Body)
	}
}

func TestAdminAccountsThroughTheAPI(t *testing.T) {
	f := newAPI(t)
	c := f.browser()
	c.setupAndSignIn("owner", testPassword)
	helper := c.mustAPI("POST", "/admins", map[string]string{"name": "helper", "password": testPassword2}, 201)
	helperID := helper.JSON["id"].(string)
	if r := c.api("POST", "/admins", map[string]string{"name": "Helper", "password": testPassword2}); r.Status != 409 {
		t.Fatalf("duplicate name = %d", r.Status)
	}
	// 자기 자신은 지울 수 없다.
	me := c.mustAPI("GET", "/session", nil, 200).JSON["admin"].(map[string]any)["id"].(string)
	if r := c.api("DELETE", "/admins/"+me, nil); r.Status != 409 || errorCode(r) != "conflict/self_delete" {
		t.Fatalf("delete self = %d %s", r.Status, r.Body)
	}
	// 암호 바꾸기
	if r := c.api("PUT", "/admins/"+me+"/password", map[string]string{"currentPassword": "nope nope nope", "newPassword": "a brand new passphrase"}); r.Status != 422 || errorCode(r) != "invalid_value/current_password_wrong" {
		t.Fatalf("wrong current password = %d %s", r.Status, r.Body)
	}
	c.mustAPI("PUT", "/admins/"+me+"/password", map[string]string{"currentPassword": testPassword, "newPassword": "a brand new passphrase"}, 204)
	c.mustAPI("GET", "/session", nil, 200) // 지금 세션은 유지된다
	other := f.browser()
	other.signIn("helper", testPassword2)
	c.mustAPI("DELETE", "/admins/"+helperID, nil, 204)
	if r := other.api("GET", "/session", nil); r.Status != 401 {
		t.Fatalf("a deleted administrator's session = %d", r.Status)
	}
}

func TestAuditThroughTheAPIFiltersAndPages(t *testing.T) {
	f := newAPI(t)
	c := f.browser()
	c.setupAndSignIn("owner", testPassword)
	c.mustAPI("PUT", "/software", map[string]any{"debian": []string{"jq"}}, 200)
	c.mustAPI("PUT", "/network", map[string]any{"allowedPorts": []int{443}, "maxConnectionsPerSession": 5, "maxNewConnectionsPerSecond": 5}, 200)
	f.browser().api("POST", "/login", map[string]string{"name": "owner", "password": "wrong password 1"})

	all := c.mustAPI("GET", "/audit?limit=100", nil, 200)
	if all.JSON["total"].(float64) < 5 {
		t.Fatalf("audit = %s", all.Body)
	}
	newest := all.JSON["entries"].([]any)[0].(map[string]any)
	if newest["action"] != "session.login_failed" || newest["outcome"] != "failed" {
		t.Fatalf("newest = %v", newest)
	}
	only := c.mustAPI("GET", "/audit?category=network.", nil, 200)
	if only.JSON["total"].(float64) != 1 || only.JSON["entries"].([]any)[0].(map[string]any)["action"] != "network.update" {
		t.Fatalf("category filter = %s", only.Body)
	}
	if found := c.mustAPI("GET", "/audit?q=jq", nil, 200); found.JSON["total"].(float64) != 1 {
		t.Fatalf("text search = %s", found.Body)
	}
	if found := c.mustAPI("GET", "/audit?q=%25", nil, 200); found.JSON["total"].(float64) != 0 {
		t.Fatalf("a literal percent sign matched everything: %s", found.Body)
	}
	paged := c.mustAPI("GET", "/audit?limit=2&offset=1", nil, 200)
	if len(paged.JSON["entries"].([]any)) != 2 || paged.JSON["total"] != all.JSON["total"] {
		t.Fatalf("paging = %s", paged.Body)
	}
}
