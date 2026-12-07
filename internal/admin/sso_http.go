package admin

import (
	"cmp"
	"container/list"
	"context"
	"crypto/subtle"
	"errors"
	"html"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/lawnect/sandboxer/internal/clientaddr"
	"golang.org/x/oauth2"
)

const (
	// ssoCookie는 진행 중인 OIDC 로그인의 state를 담는다.
	ssoCookie         = "sandboxer_admin_sso"
	ssoCallbackPath   = apiPrefix + "/sso/callback"
	ssoStateTTL       = 10 * time.Minute
	maxSSOPending     = 8192
	maxSSOPerClient   = 3
	ssoDiscoveryRetry = 10 * time.Second
	ssoProviderTTL    = time.Hour
)

type ssoPending struct {
	nonce    string
	verifier string
	returnTo string
	client   string
	expires  time.Time
}

type ssoProvider struct {
	issuer   string
	provider *oidc.Provider
	fetched  time.Time
}

type ssoEntry struct {
	key             string
	p               ssoPending
	inOrder, inMine *list.Element
}

// ssoState는 진행 중인 OIDC 로그인 상태와 발급자 discovery 캐시를 메모리에 보관한다.
// 클라이언트 IP당 최대 3건, 전체 최대 8192건으로 제한해 다른 관리자의 로그인 진행을 밀어내지 못하게 한다.
type ssoState struct {
	mu      sync.Mutex
	pending map[string]*ssoEntry
	order   list.List
	clients map[string]*list.List

	provider    *ssoProvider
	discovering sync.Mutex
	failedAt    time.Time
	failure     error
	failedFor   string
}

func (st *ssoState) put(state string, p ssoPending, now time.Time) bool {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.pending == nil {
		st.pending, st.clients = map[string]*ssoEntry{}, map[string]*list.List{}
	}
	for first := st.order.Front(); first != nil && !now.Before(first.Value.(*ssoEntry).p.expires); first = st.order.Front() {
		st.remove(first.Value.(*ssoEntry))
	}
	if mine := st.clients[p.client]; mine != nil && mine.Len() >= maxSSOPerClient {
		st.remove(mine.Front().Value.(*ssoEntry))
	} else if len(st.pending) >= maxSSOPending {
		return false
	}
	if last := st.order.Back(); last != nil && last.Value.(*ssoEntry).p.expires.After(p.expires) {
		p.expires = last.Value.(*ssoEntry).p.expires
	}
	entry := &ssoEntry{key: hashToken(state), p: p}
	if same, ok := st.pending[entry.key]; ok {
		st.remove(same)
	}
	mine := st.clients[p.client]
	if mine == nil {
		mine = list.New()
		st.clients[p.client] = mine
	}
	entry.inOrder, entry.inMine = st.order.PushBack(entry), mine.PushBack(entry)
	st.pending[entry.key] = entry
	return true
}

func (st *ssoState) take(state string, now time.Time) (ssoPending, bool) {
	st.mu.Lock()
	defer st.mu.Unlock()
	entry, ok := st.pending[hashToken(state)]
	if !ok {
		return ssoPending{}, false
	}
	st.remove(entry)
	return entry.p, now.Before(entry.p.expires)
}

func (st *ssoState) remove(entry *ssoEntry) {
	delete(st.pending, entry.key)
	st.order.Remove(entry.inOrder)
	mine := st.clients[entry.p.client]
	if mine.Remove(entry.inMine); mine.Len() == 0 {
		delete(st.clients, entry.p.client)
	}
}

// oidcHTTPClient는 OIDC 공급자 호출용 클라이언트다. 타임아웃을 두고 https 리디렉션만 최대 3회 따라간다.
var oidcHTTPClient = &http.Client{
	Timeout: 10 * time.Second,
	CheckRedirect: func(r *http.Request, via []*http.Request) error {
		if len(via) >= 3 || r.URL.Scheme != "https" {
			return http.ErrUseLastResponse
		}
		return nil
	},
}

func (c *Console) oidcContext(ctx context.Context) context.Context {
	client := cmp.Or(c.cfg.SSOHTTPClient, oidcHTTPClient)
	return oidc.ClientContext(ctx, client)
}

func (c *Console) discoverProvider(issuer string) (*oidc.Provider, error) {
	st := &c.sso
	cached := func() *oidc.Provider {
		st.mu.Lock()
		defer st.mu.Unlock()
		if p := st.provider; p != nil && p.issuer == issuer && c.store.now().Sub(p.fetched) < ssoProviderTTL {
			return p.provider
		}
		return nil
	}
	if p := cached(); p != nil {
		return p, nil
	}
	st.discovering.Lock()
	defer st.discovering.Unlock()
	if p := cached(); p != nil {
		return p, nil
	}
	if st.failure != nil && st.failedFor == issuer && c.store.now().Sub(st.failedAt) < ssoDiscoveryRetry {
		return nil, st.failure
	}
	// go-oidc가 키 갱신에 이 문맥을 계속 쓰므로 요청 문맥이 아닌 Background를 넘긴다.
	p, err := oidc.NewProvider(c.oidcContext(context.Background()), issuer)
	if err != nil {
		st.failure, st.failedAt, st.failedFor = err, c.store.now(), issuer
		return nil, err
	}
	st.failure = nil
	st.mu.Lock()
	st.provider = &ssoProvider{issuer: issuer, provider: p, fetched: c.store.now()}
	st.mu.Unlock()
	return p, nil
}

// canonicalHostPort는 호스트:포트 문자열을 비교용 표준 형식으로 맞춘다(기본 포트 제거·소문자·IPv6 정규화).
func canonicalHostPort(hostPort, scheme string) string {
	host, port := hostPort, ""
	if h, p, err := net.SplitHostPort(hostPort); err == nil {
		host, port = h, p
	}
	host = strings.ToLower(strings.Trim(host, "[]"))
	if addr, err := netip.ParseAddr(host); err == nil {
		host = addr.Unmap().String()
	}
	if (scheme == "https" && port == "443") || (scheme == "http" && port == "80") {
		port = ""
	}
	if port != "" {
		return net.JoinHostPort(host, port)
	}
	if strings.Contains(host, ":") {
		return "[" + host + "]"
	}
	return host
}

// ssoBaseURL은 OIDC 리디렉션 URI의 기준 출처(https://<admin-host>)를 돌려준다.
// 요청의 Host 헤더는 절대 쓰지 않고 설정(--admin-host 또는 시험의 SSOPublicURL)에서만 구한다.
func (c *Console) ssoBaseURL() string {
	if base := strings.TrimSuffix(strings.TrimSpace(c.cfg.SSOPublicURL), "/"); base != "" {
		return base
	}
	tlsPort := ""
	if c.cfg.TLS != nil {
		if _, p, err := net.SplitHostPort(c.cfg.Listen); err == nil && p != "" && p != "443" {
			tlsPort = p
		}
	}
	for _, raw := range c.cfg.AllowedHosts {
		host := strings.TrimSpace(raw)
		if host == "" {
			continue
		}
		name, port := host, ""
		if h, p, err := net.SplitHostPort(host); err == nil {
			name, port = h, p
		}
		name = strings.ToLower(strings.Trim(name, "[]"))
		if name == "" || loopbackName(name) {
			continue
		}
		if port == "" && tlsPort != "" {
			port = tlsPort
		}
		authority := canonicalHostPort(name, "https")
		if port != "" && port != "443" {
			authority = net.JoinHostPort(strings.Trim(authority, "[]"), port)
		}
		return "https://" + authority
	}
	return ""
}

func (c *Console) ssoRedirectURI() string {
	base := c.ssoBaseURL()
	if base == "" {
		return ""
	}
	return base + ssoCallbackPath
}

func (c *Console) ssoPostLogoutURI() string {
	base := c.ssoBaseURL()
	if base == "" {
		return ""
	}
	return base + "/"
}

// isLocalAdminRequest는 요청이 루프백 관리 포트(예: SSH 포트 포워딩)에서 직접 왔는지 본다.
// 프록시 전달 헤더가 있거나 피어·클라이언트 주소 중 하나라도 루프백이 아니면 공개 요청으로 본다.
func (c *Console) isLocalAdminRequest(r *http.Request) bool {
	if r.Header.Get("X-Forwarded-For") != "" || r.Header.Get("X-Forwarded-Proto") != "" || r.Header.Get("Forwarded") != "" {
		return false
	}
	host := r.Host
	if h, _, err := net.SplitHostPort(r.Host); err == nil {
		host = h
	}
	host = strings.ToLower(strings.Trim(host, "[]"))
	if !loopbackName(host) {
		return false
	}
	info, ok := clientaddr.Lookup(r)
	if ok {
		peer, err1 := netip.ParseAddr(info.Peer)
		ip, err2 := netip.ParseAddr(info.IP)
		return err1 == nil && peer.IsLoopback() && err2 == nil && ip.IsLoopback()
	}
	ip, err := netip.ParseAddr(clientIP(r))
	return err == nil && ip.IsLoopback()
}

// hostMatchesSSO는 이 요청의 Host가 OIDC 콜백이 돌아올 호스트와 같은지 확인한다.
// 다른 호스트에서 시작하면 콜백 때 state 쿠키가 전달되지 않는다.
func (c *Console) hostMatchesSSO(r *http.Request) bool {
	base := c.ssoBaseURL()
	if base == "" {
		return false
	}
	u, err := url.Parse(base)
	if err != nil || u.Host == "" {
		return false
	}
	reqScheme := "http"
	if secureRequest(r) {
		reqScheme = "https"
	}
	return canonicalHostPort(u.Host, u.Scheme) == canonicalHostPort(r.Host, reqScheme)
}

func (c *Console) signInOptions(r *http.Request, setupRequired bool) (passwordAllowed, ssoAllowedNow bool, err error) {
	if setupRequired {
		return true, false, nil
	}
	settings, _, _, secretUnreadable, err := c.store.SSO(r.Context())
	if err != nil {
		return false, false, err
	}
	if !settings.Enabled {
		return true, false, nil
	}
	ssoAllowedNow = c.hostMatchesSSO(r) && !secretUnreadable
	passwordAllowed = settings.PasswordLogin || c.isLocalAdminRequest(r)
	return passwordAllowed, ssoAllowedNow, nil
}

func oauthConfig(settings SSOSettings, provider *oidc.Provider, redirectURI string) *oauth2.Config {
	return &oauth2.Config{
		ClientID:     settings.ClientID,
		ClientSecret: settings.ClientSecret,
		Endpoint:     provider.Endpoint(),
		RedirectURL:  redirectURI,
		Scopes:       settings.Scopes,
	}
}

// safeReturnPath는 로그인 뒤 돌아갈 콘솔 내부 경로만 통과시킨다. 외부 이동 위험이 있으면 "/"로 바꾼다.
func safeReturnPath(path string) string {
	if path == "" || len(path) > 256 || path[0] != '/' || strings.HasPrefix(path, "//") || strings.ContainsAny(path, "\\?#\r\n\t") {
		return "/"
	}
	return path
}

func ssoFailed(w http.ResponseWriter, r *http.Request, returnTo, code string) {
	http.Redirect(w, r, safeReturnPath(returnTo)+"?sso_error="+code, http.StatusSeeOther)
}

func claimStrings(value any) []string {
	switch v := value.(type) {
	case string:
		return []string{v}
	case []any:
		out := make([]string, 0, len(v))
		for _, item := range v {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

func setSSOCookie(w http.ResponseWriter, r *http.Request, value string, maxAge int) {
	http.SetCookie(w, &http.Cookie{
		Name: ssoCookie, Value: value, Path: "/", MaxAge: maxAge,
		HttpOnly: true, Secure: secureRequest(r), SameSite: http.SameSiteLaxMode,
	})
}

// ssoLogoutURL은 공급자가 end_session_endpoint를 제공하면 RP-initiated logout 주소를 만들어 돌려준다.
// 세션에 기록된 발급자와 현재 SSO 발급자가 같을 때만 id_token_hint를 넘긴다.
func (c *Console) ssoLogoutURL(r *http.Request, idToken, ssoIssuer string) string {
	if idToken == "" || ssoIssuer == "" || !c.hostMatchesSSO(r) {
		return ""
	}
	settings, _, _, _, err := c.store.SSO(r.Context())
	if err != nil || !settings.Enabled || settings.Issuer != ssoIssuer {
		return ""
	}
	provider, err := c.discoverProvider(settings.Issuer)
	if err != nil {
		return ""
	}
	var claims struct {
		EndSession string `json:"end_session_endpoint"`
	}
	if provider.Claims(&claims) != nil || claims.EndSession == "" {
		return ""
	}
	endpoint, err := url.Parse(claims.EndSession)
	if err != nil || endpoint.Scheme != "https" || endpoint.Host == "" {
		return ""
	}
	postLogout := c.ssoPostLogoutURI()
	if postLogout == "" {
		return ""
	}
	q := endpoint.Query()
	q.Set("client_id", settings.ClientID)
	q.Set("id_token_hint", idToken)
	q.Set("post_logout_redirect_uri", postLogout)
	endpoint.RawQuery = q.Encode()
	return endpoint.String()
}

func (c *Console) ssoStart(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	returnTo := safeReturnPath(r.URL.Query().Get("return"))
	required, err := c.store.SetupRequired(r.Context())
	if err != nil {
		slog.Error("SSO start failed reading setup state", "error", err)
		ssoFailed(w, r, returnTo, "sso_unavailable")
		return
	}
	if required {
		// 첫 관리자 설정이 끝나기 전에는 SSO로 계정을 만들 수 없다.
		ssoFailed(w, r, returnTo, "sso_unavailable")
		return
	}
	settings, _, _, secretUnreadable, err := c.store.SSO(r.Context())
	if err != nil {
		slog.Error("SSO start failed reading settings", "error", err)
		ssoFailed(w, r, returnTo, "sso_unavailable")
		return
	}
	if !settings.Enabled || secretUnreadable || !c.hostMatchesSSO(r) {
		if secretUnreadable {
			slog.Warn("SSO start refused because the stored client secret is unreadable")
		}
		ssoFailed(w, r, returnTo, "sso_unavailable")
		return
	}
	ip := rateLimitIP(clientIP(r))
	now := c.store.now()
	if blocked, _ := c.store.failures.blocked("ip:"+ip, ipLimit, now); blocked {
		ssoFailed(w, r, returnTo, "sso_busy")
		return
	}
	provider, err := c.discoverProvider(settings.Issuer)
	if err != nil {
		slog.Warn("SSO discovery failed", "issuer", settings.Issuer, "error", err)
		ssoFailed(w, r, returnTo, "provider_unreachable")
		return
	}
	redirectURI := c.ssoRedirectURI()
	if redirectURI == "" {
		ssoFailed(w, r, returnTo, "sso_unavailable")
		return
	}
	state, err := newToken(32)
	if err != nil {
		slog.Error("SSO start failed generating state", "error", err)
		ssoFailed(w, r, returnTo, "sso_unavailable")
		return
	}
	nonce, err := newToken(24)
	if err != nil {
		slog.Error("SSO start failed generating nonce", "error", err)
		ssoFailed(w, r, returnTo, "sso_unavailable")
		return
	}
	verifier := oauth2.GenerateVerifier()
	if !c.sso.put(state, ssoPending{nonce: nonce, verifier: verifier, returnTo: returnTo, client: ip, expires: now.Add(ssoStateTTL)}, now) {
		ssoFailed(w, r, returnTo, "sso_busy")
		return
	}
	setSSOCookie(w, r, state, int(ssoStateTTL.Seconds()))
	authURL := oauthConfig(settings, provider, redirectURI).AuthCodeURL(state, oidc.Nonce(nonce), oauth2.S256ChallengeOption(verifier))
	http.Redirect(w, r, authURL, http.StatusFound)
}

func (c *Console) ssoCallback(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	query := r.URL.Query()
	cookie, _ := r.Cookie(ssoCookie)
	setSSOCookie(w, r, "", -1)
	state := query.Get("state")
	if cookie == nil || state == "" || subtle.ConstantTimeCompare([]byte(cookie.Value), []byte(state)) != 1 {
		ssoFailed(w, r, "/", "invalid_state")
		return
	}
	now := c.store.now()
	pending, ok := c.sso.take(state, now)
	if !ok {
		ssoFailed(w, r, "/", "invalid_state")
		return
	}
	ip := clientIP(r)
	if blocked, _ := c.store.failures.blocked("ip:"+rateLimitIP(ip), ipLimit, now); blocked {
		ssoFailed(w, r, pending.returnTo, "sso_busy")
		return
	}
	fail := func(code, reason, email string) {
		c.store.RecordSSOFailure(r.Context(), ip, email, reason)
		ssoFailed(w, r, pending.returnTo, code)
	}
	if query.Get("error") != "" {
		fail("provider_denied", "provider_error", "")
		return
	}
	code := query.Get("code")
	if code == "" {
		fail("token_failed", "missing_code", "")
		return
	}
	required, err := c.store.SetupRequired(r.Context())
	if err != nil {
		slog.Error("SSO callback failed reading setup state", "error", err)
		ssoFailed(w, r, pending.returnTo, "sso_unavailable")
		return
	}
	if required {
		ssoFailed(w, r, pending.returnTo, "sso_unavailable")
		return
	}
	settings, _, _, secretUnreadable, err := c.store.SSO(r.Context())
	if err != nil {
		slog.Error("SSO callback failed reading settings", "error", err)
		ssoFailed(w, r, pending.returnTo, "sso_unavailable")
		return
	}
	if !settings.Enabled || secretUnreadable || !c.hostMatchesSSO(r) {
		ssoFailed(w, r, pending.returnTo, "sso_unavailable")
		return
	}
	provider, err := c.discoverProvider(settings.Issuer)
	if err != nil {
		slog.Warn("SSO discovery failed on callback", "issuer", settings.Issuer, "error", err)
		ssoFailed(w, r, pending.returnTo, "provider_unreachable")
		return
	}
	redirectURI := c.ssoRedirectURI()
	if redirectURI == "" {
		ssoFailed(w, r, pending.returnTo, "sso_unavailable")
		return
	}
	ctx := c.oidcContext(r.Context())
	token, err := oauthConfig(settings, provider, redirectURI).Exchange(ctx, code, oauth2.VerifierOption(pending.verifier))
	if err != nil {
		slog.Warn("SSO token exchange failed", "error", err)
		fail("token_failed", "token_exchange", "")
		return
	}
	raw, _ := token.Extra("id_token").(string)
	idToken, err := provider.Verifier(&oidc.Config{ClientID: settings.ClientID}).Verify(ctx, raw)
	if err != nil || subtle.ConstantTimeCompare([]byte(idToken.Nonce), []byte(pending.nonce)) != 1 {
		slog.Warn("SSO ID token verification failed", "error", err)
		fail("token_failed", "invalid_token", "")
		return
	}
	var claims struct {
		Email         string `json:"email"`
		EmailVerified any    `json:"email_verified"`
	}
	var all map[string]any
	if idToken.Claims(&claims) != nil || idToken.Claims(&all) != nil {
		fail("token_failed", "invalid_token", "")
		return
	}
	rawEmail := strings.TrimSpace(claims.Email)
	email := strings.ToLower(rawEmail)
	if (claims.EmailVerified != true && claims.EmailVerified != "true") || !asciiOnly(rawEmail) || !validSSOEmail(email) {
		fail("not_allowed", "unverified_email", email)
		return
	}
	if !ssoAllowed(settings, email, claimStrings(all[settings.GroupsClaim])) {
		fail("not_allowed", "not_allowed", email)
		return
	}
	session, err := c.store.SSOAdminLogin(r.Context(), idToken.Issuer, idToken.Subject, email, raw, Actor{IP: ip})
	if errors.Is(err, errSSOIdentityMismatch) {
		fail("not_allowed", "identity_mismatch", email)
		return
	}
	if err != nil {
		slog.Error("SSO session creation failed", "error", err)
		ssoFailed(w, r, pending.returnTo, "sso_unavailable")
		return
	}
	setSessionCookie(w, r, session.Token, session.ExpiresAt)
	// 세션 쿠키가 SameSite=Strict라서 공급자 사이트에서 이어진 302 리디렉션에서는 다음 요청에 쿠키가 붙지 않을 수 있다.
	// meta refresh 페이지로 같은 출처의 새 탐색을 시작하면 세션 쿠키가 정상 전달된다.
	target := html.EscapeString(pending.returnTo)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(`<!doctype html><meta charset="utf-8"><meta http-equiv="refresh" content="0;url=` + target + `"><title>Sandboxer</title><a href="` + target + `">Continue</a>`))
}

// SSOView는 관리 콘솔 API가 돌려주는 SSO 설정이다. 시크릿 원문은 절대 싣지 않는다.
type SSOView struct {
	Enabled                bool     `json:"enabled"`
	Label                  string   `json:"label"`
	Issuer                 string   `json:"issuer"`
	ClientID               string   `json:"clientId"`
	ClientSecretSet        bool     `json:"clientSecretSet"`
	ClientSecretHint       string   `json:"clientSecretHint"`
	ClientSecretUnreadable bool     `json:"clientSecretUnreadable,omitempty"`
	Scopes                 []string `json:"scopes"`
	GroupsClaim            string   `json:"groupsClaim"`
	AllowedUsers           []string `json:"allowedUsers"`
	AllowedGroups          []string `json:"allowedGroups"`
	PasswordLogin          bool     `json:"passwordLogin"`
	RedirectURI            string   `json:"redirectUri"`
	PostLogoutRedirectURI  string   `json:"postLogoutRedirectUri"`
	Available              bool     `json:"available"`
	Source                 string   `json:"source"`
	Environment            bool     `json:"environment"`
	UpdatedAt              string   `json:"updatedAt,omitempty"`
}

func (c *Console) ssoView(settings SSOSettings, source, updatedAt string, secretUnreadable bool) SSOView {
	redirectURI := c.ssoRedirectURI()
	return SSOView{
		Enabled:                settings.Enabled,
		Label:                  settings.Label,
		Issuer:                 settings.Issuer,
		ClientID:               settings.ClientID,
		ClientSecretSet:        settings.ClientSecret != "" || secretUnreadable,
		ClientSecretHint:       settings.SecretHint(),
		ClientSecretUnreadable: secretUnreadable,
		Scopes:                 settings.Scopes,
		GroupsClaim:            settings.GroupsClaim,
		AllowedUsers:           settings.AllowedUsers,
		AllowedGroups:          settings.AllowedGroups,
		PasswordLogin:          settings.PasswordLogin,
		RedirectURI:            redirectURI,
		PostLogoutRedirectURI:  c.ssoPostLogoutURI(),
		Available:              redirectURI != "",
		Source:                 source,
		Environment:            c.store.hasEnvSSO(),
		UpdatedAt:              updatedAt,
	}
}

func (c *Console) getSSO(cl *call) (any, error) {
	settings, source, updatedAt, secretUnreadable, err := c.store.SSO(cl.r.Context())
	if err != nil {
		return nil, internal(err)
	}
	return c.ssoView(settings, source, updatedAt, secretUnreadable), nil
}

func (c *Console) putSSO(cl *call) (any, error) {
	var in SSOInput
	if e := decode(cl, &in); e != nil {
		return nil, e
	}
	saved, updatedAt, secretUnreadable, e := c.store.UpdateSSO(cl.r.Context(), cl.who, cl.p.TokenHash, in)
	if e != nil {
		return nil, e
	}
	return c.ssoView(saved, "database", updatedAt, secretUnreadable), nil
}

func (c *Console) resetSSO(cl *call) (any, error) {
	saved, e := c.store.ResetSSO(cl.r.Context(), cl.who, cl.p.TokenHash)
	if e != nil {
		return nil, e
	}
	return c.ssoView(saved, "default", "", false), nil
}

func (c *Console) testSSO(cl *call) (any, error) {
	var in struct {
		Issuer string `json:"issuer"`
	}
	if e := decode(cl, &in); e != nil {
		return nil, e
	}
	issuer := strings.TrimSpace(in.Issuer)
	if !ValidIssuer(issuer) {
		return nil, invalid("issuer", "invalid_issuer", "enter an https issuer URL without query or fragment")
	}
	ctx, cancel := context.WithTimeout(cl.r.Context(), 10*time.Second)
	defer cancel()
	provider, err := oidc.NewProvider(c.oidcContext(ctx), issuer)
	if err != nil {
		return nil, &Error{Status: http.StatusBadGateway, Code: "provider_unreachable", Message: "could not reach the OIDC provider", Cause: err}
	}
	return map[string]string{"authorizationEndpoint": provider.Endpoint().AuthURL}, nil
}
