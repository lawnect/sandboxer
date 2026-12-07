package admin

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/lawnect/sandboxer/internal/egress"
)

// fakeOIDC는 실제 TLS(https://) 위에서 OIDC discovery·JWKS·토큰 교환·ID 토큰 서명을 수행하는 시험용 공급자다.
type fakeOIDC struct {
	server  *httptest.Server
	key     *rsa.PrivateKey
	kid     string
	claims  map[string]any
	wantSec string
	badCode bool
	nonce   string
	pkce    string
}

func newFakeOIDC(t *testing.T) *fakeOIDC {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeOIDC{
		key: key,
		kid: "test-key-1",
		claims: map[string]any{
			"sub":            "user-1",
			"email":          "alice@example.com",
			"email_verified": true,
			"groups":         []string{"sandboxer-admins"},
		},
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		issuer := f.server.URL
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issuer":                                issuer,
			"authorization_endpoint":                issuer + "/authorize",
			"token_endpoint":                        issuer + "/token",
			"jwks_uri":                              issuer + "/jwks",
			"end_session_endpoint":                  issuer + "/logout",
			"id_token_signing_alg_values_supported": []string{"RS256"},
		})
	})
	mux.HandleFunc("GET /jwks", func(w http.ResponseWriter, r *http.Request) {
		pub := &f.key.PublicKey
		n := base64.RawURLEncoding.EncodeToString(pub.N.Bytes())
		e := base64.RawURLEncoding.EncodeToString(big.NewInt(int64(pub.E)).Bytes())
		_ = json.NewEncoder(w).Encode(map[string]any{
			"keys": []map[string]any{{
				"kty": "RSA", "use": "sig", "alg": "RS256", "kid": f.kid, "n": n, "e": e,
			}},
		})
	})
	mux.HandleFunc("POST /token", func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			http.Error(w, "bad form", 400)
			return
		}
		if f.badCode || r.FormValue("code") != "good-code" {
			http.Error(w, "invalid_grant", 400)
			return
		}
		if f.wantSec != "" {
			_, secret, ok := r.BasicAuth()
			if !ok {
				secret = r.FormValue("client_secret")
			}
			if secret != f.wantSec {
				http.Error(w, "invalid_client", 401)
				return
			}
		}
		if f.pkce != "" {
			sum := sha256.Sum256([]byte(r.FormValue("code_verifier")))
			if base64.RawURLEncoding.EncodeToString(sum[:]) != f.pkce {
				http.Error(w, "invalid_pkce", 400)
				return
			}
		}
		now := time.Now()
		payload := map[string]any{
			"iss":   f.server.URL,
			"aud":   "sandboxer-client",
			"iat":   now.Unix(),
			"exp":   now.Add(10 * time.Minute).Unix(),
			"nonce": f.nonce,
		}
		for k, v := range f.claims {
			payload[k] = v
		}
		idToken := f.signJWT(t, payload)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token": "acc-1",
			"token_type":   "Bearer",
			"id_token":     idToken,
		})
	})
	f.server = httptest.NewTLSServer(mux)
	t.Cleanup(f.server.Close)
	return f
}

func (f *fakeOIDC) signJWT(t *testing.T, payload map[string]any) string {
	t.Helper()
	hdr, _ := json.Marshal(map[string]any{"alg": "RS256", "typ": "JWT", "kid": f.kid})
	body, _ := json.Marshal(payload)
	signing := base64.RawURLEncoding.EncodeToString(hdr) + "." + base64.RawURLEncoding.EncodeToString(body)
	sum := sha256.Sum256([]byte(signing))
	sig, err := rsa.SignPKCS1v15(rand.Reader, f.key, crypto.SHA256, sum[:])
	if err != nil {
		t.Fatal(err)
	}
	return signing + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func newSSOAPI(t *testing.T, idp *fakeOIDC, envSSO *SSOSettings) *apiFixture {
	t.Helper()
	store := newTestStore(t)
	if envSSO != nil {
		cp := *envSSO
		store.envSSO = &cp
	}
	images := newImageDir(t, "sample").dir
	holder := egress.NewHolder(nil)
	assets := fstest.MapFS{"admin/index.html": {Data: []byte("<!doctype html><title>console</title>")}}
	var httpClient *http.Client
	if idp != nil {
		httpClient = idp.server.Client()
	}
	var server *httptest.Server
	cfg := Config{
		Listen:        "127.0.0.1:18090",
		DataDir:       store.dir,
		ImageDir:      images,
		Assets:        assets,
		Egress:        holder,
		AllowedHosts:  []string{"console.example.com"},
		SSOHTTPClient: httpClient,
	}
	console, err := newConsole(context.Background(), store.Store, cfg)
	if err != nil {
		t.Fatal(err)
	}
	server = httptest.NewServer(console)
	console.cfg.SSOPublicURL = server.URL
	t.Cleanup(func() { server.Close(); console.builder.Close() })
	return &apiFixture{t: t, store: store, console: console, server: server, holder: holder, images: images}
}

func TestSSOFromEnv(t *testing.T) {
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

	sso, warns := SSOFromEnv(env(map[string]string{
		"SANDBOXER_OIDC_ISSUER":        "https://idp.example.com/realms/main/",
		"SANDBOXER_OIDC_CLIENT_ID":     "sandboxer",
		"SANDBOXER_OIDC_CLIENT_SECRET": "top-secret-1234",
		"SANDBOXER_OIDC_LABEL":         `"Keycloak"`,
		"SANDBOXER_ADMIN_EMAILS":       "Alice@Example.com, @corp.example",
		"SANDBOXER_ADMIN_GROUPS":       "Platform Admins, sre-team",
		"SANDBOXER_PASSWORD_LOGIN":     "false",
	}))
	if len(warns) != 0 || sso == nil {
		t.Fatalf("expected valid env SSO, got sso=%+v warns=%v", sso, warns)
	}
	if sso.Issuer != "https://idp.example.com/realms/main/" || sso.Label != "Keycloak" || sso.PasswordLogin || sso.SecretHint() != "1234" {
		t.Fatalf("unexpected normalized SSO: %+v", sso)
	}
	if len(sso.AllowedGroups) != 2 || sso.AllowedGroups[0] != "Platform Admins" || sso.AllowedGroups[1] != "sre-team" {
		t.Fatalf("unexpected allowed groups (spaces must be preserved): %v", sso.AllowedGroups)
	}
	if len(sso.AllowedUsers) != 2 || sso.AllowedUsers[0] != "alice@example.com" || sso.AllowedUsers[1] != "@corp.example" {
		t.Fatalf("unexpected allowed users: %v", sso.AllowedUsers)
	}

	// 발급자 없이 다른 변수만 있으면 경고를 남기고 끈다.
	sso, warns = SSOFromEnv(env(map[string]string{"SANDBOXER_OIDC_CLIENT_ID": "abc"}))
	if sso != nil || len(warns) == 0 {
		t.Fatalf("expected warning without issuer, got sso=%v warns=%v", sso, warns)
	}

	// http 발급자·빈 허용 목록·잘못된 불리언은 거절한다.
	for name, vars := range map[string]map[string]string{
		"http issuer":  {"SANDBOXER_OIDC_ISSUER": "http://idp.example.com", "SANDBOXER_OIDC_CLIENT_ID": "x", "SANDBOXER_ADMIN_EMAILS": "a@example.com"},
		"no allowlist": {"SANDBOXER_OIDC_ISSUER": "https://idp.example.com", "SANDBOXER_OIDC_CLIENT_ID": "x"},
		"bad email":    {"SANDBOXER_OIDC_ISSUER": "https://idp.example.com", "SANDBOXER_OIDC_CLIENT_ID": "x", "SANDBOXER_ADMIN_EMAILS": "not-email"},
		"bad bool":     {"SANDBOXER_OIDC_ISSUER": "https://idp.example.com", "SANDBOXER_OIDC_CLIENT_ID": "x", "SANDBOXER_ADMIN_EMAILS": "a@example.com", "SANDBOXER_PASSWORD_LOGIN": "maybe"},
	} {
		sso, warns := SSOFromEnv(env(vars))
		if sso != nil || len(warns) == 0 {
			t.Errorf("%s: expected off with warning, got sso=%v warns=%v", name, sso, warns)
		}
	}
}

func TestSSOSettingsTestAndEnvLock(t *testing.T) {
	idp := newFakeOIDC(t)
	f := newSSOAPI(t, idp, nil)
	c := f.browser()
	c.setupAndSignIn("owner", testPassword)

	// 연결 테스트: http 주소 거절, 유효한 공급자 성공.
	r := c.api("POST", "/sso/test", map[string]any{"issuer": "http://insecure.example"})
	if r.Status != 422 {
		t.Fatalf("http issuer test = %d %s", r.Status, r.Body)
	}
	r = c.mustAPI("POST", "/sso/test", map[string]any{"issuer": idp.server.URL}, 200)
	if r.JSON["authorizationEndpoint"] != idp.server.URL+"/authorize" {
		t.Fatalf("unexpected authorizationEndpoint: %s", r.Body)
	}

	// 허용 사용자/그룹 없이 활성화하면 거절된다.
	r = c.api("PUT", "/sso", map[string]any{
		"enabled": true, "issuer": idp.server.URL, "clientId": "sandboxer-client", "passwordLogin": true,
	})
	if r.Status != 422 {
		t.Fatalf("empty allowlist = %d %s", r.Status, r.Body)
	}

	// 저장 시 시크릿은 응답과 settings 테이블에 평문으로 남지 않고 힌트만 돌려준다.
	r = c.mustAPI("PUT", "/sso", map[string]any{
		"enabled": true, "label": "Corp IdP", "issuer": idp.server.URL,
		"clientId": "sandboxer-client", "clientSecret": "super-secret-9876",
		"allowedUsers": []string{"alice@example.com"}, "allowedGroups": []string{}, "passwordLogin": true,
	}, 200)
	if strings.Contains(string(r.Body), "super-secret-9876") || r.JSON["clientSecretSet"] != true || r.JSON["clientSecretHint"] != "9876" {
		t.Fatalf("unexpected SSO save response: %s", r.Body)
	}
	// 시크릿을 비워 다시 저장해도 기존 시크릿을 유지한다.
	r = c.mustAPI("PUT", "/sso", map[string]any{
		"enabled": true, "label": "Corp IdP 2", "issuer": idp.server.URL,
		"clientId": "sandboxer-client", "clientSecret": "",
		"allowedUsers": []string{"alice@example.com"}, "allowedGroups": []string{}, "passwordLogin": true,
	}, 200)
	if r.JSON["clientSecretSet"] != true || r.JSON["clientSecretHint"] != "9876" {
		t.Fatalf("secret was lost on blank update: %s", r.Body)
	}

	// 환경 변수로 구성한 SSO는 콘솔에서 수정·초기화할 수 없다.
	envSSO := SSOSettings{
		Enabled: true, Issuer: idp.server.URL, ClientID: "sandboxer-client",
		AllowedUsers: []string{"@example.com"}, Scopes: []string{"openid", "email"}, GroupsClaim: "groups", PasswordLogin: true,
	}
	f2 := newSSOAPI(t, idp, &envSSO)
	c2 := f2.browser()
	c2.setupAndSignIn("owner", testPassword)
	got := c2.mustAPI("GET", "/sso", nil, 200)
	if got.JSON["source"] != "environment" || got.JSON["environment"] != true {
		t.Fatalf("expected environment source: %s", got.Body)
	}
	if put := c2.api("PUT", "/sso", map[string]any{"enabled": false}); put.Status != 409 {
		t.Fatalf("env locked PUT = %d %s", put.Status, put.Body)
	}
	if del := c2.api("DELETE", "/sso", nil); del.Status != 409 {
		t.Fatalf("env locked DELETE = %d %s", del.Status, del.Body)
	}
}

func TestSSOFlowSecurityRevocationAndLogout(t *testing.T) {
	idp := newFakeOIDC(t)
	idp.wantSec = "oidc-secret-4321"
	f := newSSOAPI(t, idp, nil)

	// 1. 초기 관리자 설정 전에는 SSO 시작이 거부된다.
	httpNoRedirect := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := httpNoRedirect.Get(f.server.URL + apiPrefix + "/sso/start?return=/ko/")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if loc := resp.Header.Get("Location"); loc != "/ko/?sso_error=sso_unavailable" {
		t.Fatalf("pre-setup sso start location = %q", loc)
	}

	// 초기 관리자 생성 후 SSO 활성화.
	owner := f.browser()
	owner.setupAndSignIn("owner", testPassword)
	owner.mustAPI("PUT", "/sso", map[string]any{
		"enabled": true, "issuer": idp.server.URL, "clientId": "sandboxer-client", "clientSecret": idp.wantSec,
		"allowedUsers": []string{"@example.com"}, "allowedGroups": []string{"sandboxer-admins"}, "passwordLogin": true,
	}, 200)

	// setup-state가 SSO 활성화를 알린다.
	st := f.browser().mustAPI("GET", "/setup-state", nil, 200)
	signIn := st.JSON["signIn"].(map[string]any)
	if signIn["sso"] != true || signIn["password"] != true {
		t.Fatalf("signIn options = %+v", signIn)
	}

	// 헬퍼: /sso/start → state·nonce·PKCE 추출 → /sso/callback 호출.
	runOIDC := func(returnTo string) (*http.Response, []*http.Cookie) {
		t.Helper()
		startResp, err := httpNoRedirect.Get(f.server.URL + apiPrefix + "/sso/start?return=" + url.QueryEscape(returnTo))
		if err != nil {
			t.Fatal(err)
		}
		startResp.Body.Close()
		if startResp.StatusCode != http.StatusFound {
			t.Fatalf("start status = %d loc=%s", startResp.StatusCode, startResp.Header.Get("Location"))
		}
		authURL, err := url.Parse(startResp.Header.Get("Location"))
		if err != nil {
			t.Fatal(err)
		}
		idp.nonce = authURL.Query().Get("nonce")
		idp.pkce = authURL.Query().Get("code_challenge")
		state := authURL.Query().Get("state")
		var stateCookie *http.Cookie
		for _, ck := range startResp.Cookies() {
			if ck.Name == ssoCookie {
				stateCookie = ck
			}
		}
		if stateCookie == nil || stateCookie.Value != state {
			t.Fatalf("missing or mismatched state cookie: %v", startResp.Cookies())
		}
		req, _ := http.NewRequest("GET", f.server.URL+ssoCallbackPath+"?code=good-code&state="+url.QueryEscape(state), nil)
		req.AddCookie(stateCookie)
		cbResp, err := httpNoRedirect.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return cbResp, cbResp.Cookies()
	}

	// 2. 정상 SSO 로그인: 세션 생성 + meta-refresh HTML + 엄격 CSP (ID 토큰은 쿠키가 아니라 서버 세션에 보관).
	cb, cookies := runOIDC("/ko/")
	cbBody := make([]byte, 4096)
	n, _ := cb.Body.Read(cbBody)
	cb.Body.Close()
	if cb.StatusCode != 200 || !strings.Contains(string(cbBody[:n]), `content="0;url=/ko/"`) {
		t.Fatalf("callback = %d %q", cb.StatusCode, string(cbBody[:n]))
	}
	if cb.Header.Get("Content-Security-Policy") != "default-src 'none'; frame-ancestors 'none'" {
		t.Fatalf("callback CSP = %q", cb.Header.Get("Content-Security-Policy"))
	}
	alice := f.browser()
	for _, ck := range cookies {
		if ck.Name == sessionCookie {
			alice.cookie = ck
		}
		if strings.Contains(ck.Name, "id_token") {
			t.Fatalf("ID token must not be stored in a browser cookie: %v", ck.Name)
		}
	}
	if alice.cookie == nil {
		t.Fatalf("missing session cookie: %v", cookies)
	}
	sess := alice.mustAPI("GET", "/session", nil, 200)
	alice.csrf = sess.JSON["csrfToken"].(string)
	adminObj := sess.JSON["admin"].(map[string]any)
	if adminObj["name"] != "alice@example.com" || adminObj["ssoOnly"] != true || adminObj["ssoBound"] != true {
		t.Fatalf("unexpected SSO admin session: %s", sess.Body)
	}

	// SSO 전용 계정은 비밀번호 로그인과 비밀번호 변경이 모두 거부된다.
	if badLogin := f.browser().api("POST", "/login", map[string]any{"name": "alice@example.com", "password": "sso"}); badLogin.Status != 401 {
		t.Fatalf("SSO-only password login = %d", badLogin.Status)
	}
	if badPW := alice.api("PUT", "/admins/"+adminObj["id"].(string)+"/password", map[string]any{"currentPassword": "x", "newPassword": "another long password"}); badPW.Status != 409 {
		t.Fatalf("SSO-only change password = %d %s", badPW.Status, badPW.Body)
	}

	// 3. 같은 이메일을 다른 subject가 주장하면 탈취를 거부한다(identity_mismatch).
	idp.claims = map[string]any{"sub": "attacker-sub", "email": "alice@example.com", "email_verified": true, "groups": []string{"sandboxer-admins"}}
	cb, _ = runOIDC("/")
	cb.Body.Close()
	if cb.StatusCode != 303 || cb.Header.Get("Location") != "/?sso_error=not_allowed" {
		t.Fatalf("identity mismatch = %d %q", cb.StatusCode, cb.Header.Get("Location"))
	}

	// 4. email_verified가 거짓이거나 그룹 불일치면 거부한다.
	idp.claims = map[string]any{"sub": "user-2", "email": "bob@example.com", "email_verified": false, "groups": []string{"sandboxer-admins"}}
	cb, _ = runOIDC("/")
	cb.Body.Close()
	if cb.StatusCode != 303 || cb.Header.Get("Location") != "/?sso_error=not_allowed" {
		t.Fatalf("unverified email = %d %q", cb.StatusCode, cb.Header.Get("Location"))
	}
	idp.claims = map[string]any{"sub": "user-2", "email": "bob@example.com", "email_verified": true, "groups": []string{"other-group"}}
	cb, _ = runOIDC("/")
	cb.Body.Close()
	if cb.StatusCode != 303 || cb.Header.Get("Location") != "/?sso_error=not_allowed" {
		t.Fatalf("wrong group = %d %q", cb.StatusCode, cb.Header.Get("Location"))
	}

	// 5. 오픈 리디렉션 return 경로는 "/"로 정리된다.
	idp.claims = map[string]any{"sub": "user-1", "email": "alice@example.com", "email_verified": true, "groups": []string{"sandboxer-admins"}}
	cb, _ = runOIDC("https://evil.example/phish")
	n, _ = cb.Body.Read(cbBody)
	cb.Body.Close()
	if cb.StatusCode != 200 || !strings.Contains(string(cbBody[:n]), `content="0;url=/"`) {
		t.Fatalf("open redirect not sanitized: %d %q", cb.StatusCode, string(cbBody[:n]))
	}

	// SSO 전용 관리자가 마지막 비밀번호 관리자를 지우려 하면 거부한다(로컬 복구 경로 유지).
	admins := alice.mustAPI("GET", "/admins", nil, 200).JSON["admins"].([]any)
	var ownerID string
	for _, item := range admins {
		m := item.(map[string]any)
		if m["name"] == "owner" {
			ownerID = m["id"].(string)
		}
	}
	if delOwner := alice.api("DELETE", "/admins/"+ownerID, nil); delOwner.Status != 409 || errorCode(delOwner) != "conflict/last_password_admin" {
		t.Fatalf("deleting last password admin = %d %s", delOwner.Status, delOwner.Body)
	}

	// 6. RP-initiated 로그아웃: 서버 세션에 저장된 ID 토큰으로 공급자 로그아웃 URL을 돌려준다.
	out := alice.api("POST", "/logout", nil)
	if out.Status != 200 {
		t.Fatalf("SSO logout status = %d %s", out.Status, out.Body)
	}
	logoutURL, _ := out.JSON["logoutUrl"].(string)
	if !strings.HasPrefix(logoutURL, idp.server.URL+"/logout?") || !strings.Contains(logoutURL, "id_token_hint=") {
		t.Fatalf("unexpected logoutUrl = %q", logoutURL)
	}

	// 7. SSO 설정에서 허용 사용자를 빼면 해당 관리자의 활성 세션이 즉시 종료된다(바꾼 본인 세션은 유지).
	cb, cookies = runOIDC("/")
	cb.Body.Close()
	alice2 := f.browser()
	for _, ck := range cookies {
		if ck.Name == sessionCookie {
			alice2.cookie = ck
		}
	}
	alice2.mustAPI("GET", "/session", nil, 200)
	owner.mustAPI("PUT", "/sso", map[string]any{
		"enabled": true, "issuer": idp.server.URL, "clientId": "sandboxer-client", "clientSecret": "",
		"allowedUsers": []string{"other@example.com"}, "allowedGroups": []string{"sandboxer-admins"}, "passwordLogin": false,
	}, 200)
	if r := alice2.api("GET", "/session", nil); r.Status != 401 {
		t.Fatalf("displaced SSO session still valid: %d", r.Status)
	}
	owner.mustAPI("GET", "/session", nil, 200)

	// 8. passwordLogin=false: 공개 호스트에서는 비밀번호 로그인을 거부하고, 루프백 관리 포트에서는 계속 허용한다.
	// 프록시 전달 헤더가 붙은 루프백 요청도 공개 요청으로 간주한다.
	pubDenied := f.browser().do("POST", apiPrefix+"/login", map[string]any{"name": "owner", "password": testPassword}, opts{
		host:   "console.example.com",
		origin: "https://console.example.com",
		extra:  http.Header{"X-Forwarded-Proto": {"https"}},
	})
	if pubDenied.Status != 403 || errorCode(pubDenied) != "password_login_disabled" {
		t.Fatalf("public password login when disabled = %d %s", pubDenied.Status, pubDenied.Body)
	}
	proxiedLoopbackDenied := f.browser().api("POST", "/login", map[string]any{"name": "owner", "password": testPassword}, opts{
		origin: strings.Replace(f.server.URL, "http://", "https://", 1),
		extra:  http.Header{"X-Forwarded-Proto": {"https"}, "X-Forwarded-For": {"127.0.0.1"}},
	})
	if proxiedLoopbackDenied.Status != 403 || errorCode(proxiedLoopbackDenied) != "password_login_disabled" {
		t.Fatalf("proxied loopback password login when disabled = %d %s", proxiedLoopbackDenied.Status, proxiedLoopbackDenied.Body)
	}
	localAllowed := f.browser().api("POST", "/login", map[string]any{"name": "owner", "password": testPassword})
	if localAllowed.Status != 200 {
		t.Fatalf("loopback password login when disabled = %d %s", localAllowed.Status, localAllowed.Body)
	}
}

func TestSSOStatePerClientIsolation(t *testing.T) {
	var st ssoState
	now := time.Now()
	// 다른 관리자의 진행 중인 로그인을 한 클라이언트의 홍수로 밀어낼 수 없다.
	if !st.put("victim-state", ssoPending{client: "198.51.100.1", expires: now.Add(ssoStateTTL)}, now) {
		t.Fatal("victim put failed")
	}
	for i := range 10 {
		st.put("flood-"+string(rune('a'+i)), ssoPending{client: "203.0.113.9", expires: now.Add(ssoStateTTL)}, now)
	}
	if _, ok := st.take("victim-state", now); !ok {
		t.Fatal("victim state was evicted by another client")
	}
	// 같은 상태는 한 번만 소비할 수 있다(재전송 방지).
	if _, ok := st.take("victim-state", now); ok {
		t.Fatal("state was consumed twice")
	}
}
