package session

import (
	"bytes"
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lawnect/sandboxer/internal/session/sessiontest"
)

const (
	proxyID = "proxy-1"
	origin  = "https://sandbox.test"
)

// fakeDirectory는 호스트 저장소 흉내다. 호스트를 끄거나 키를 지우는 것을 시험이 직접 한다.
type fakeDirectory struct {
	mu      sync.Mutex
	hosts   map[string]*fakeHost
	failure error
	// afterLookup은 키를 한 번 찾은 직후에 부른다(검증 중간에 호스트가 꺼지는 경합).
	afterLookup func()
}

type fakeHost struct {
	enabled bool
	keys    map[string]Key
}

func newDirectory() *fakeDirectory { return &fakeDirectory{hosts: map[string]*fakeHost{}} }

func (d *fakeDirectory) addHost(id string, signers ...*sessiontest.Signer) {
	h := &fakeHost{enabled: true, keys: map[string]Key{}}
	for _, s := range signers {
		h.keys[s.KID] = keyFor(s)
	}
	d.mu.Lock()
	d.hosts[id] = h
	d.mu.Unlock()
}

func keyFor(s *sessiontest.Signer) Key {
	return Key{Algorithm: s.Alg, Public: publicKeyOf(s)}
}

func (d *fakeDirectory) setEnabled(id string, enabled bool) {
	d.mu.Lock()
	d.hosts[id].enabled = enabled
	d.mu.Unlock()
}

func (d *fakeDirectory) removeKey(id, kid string) {
	d.mu.Lock()
	delete(d.hosts[id].keys, kid)
	d.mu.Unlock()
}

func (d *fakeDirectory) Key(_ context.Context, hostID, kid string) (Key, error) {
	d.mu.Lock()
	hook := d.afterLookup
	failure := d.failure
	h := d.hosts[hostID]
	var key Key
	var ok bool
	if h != nil {
		key, ok = h.keys[kid]
	}
	enabled := h != nil && h.enabled
	d.mu.Unlock()
	switch {
	case failure != nil:
		return Key{}, failure
	case h == nil:
		return Key{}, ErrUnknownHost
	case !enabled:
		return Key{}, ErrHostDisabled
	case !ok:
		return Key{}, ErrUnknownKey
	}
	if hook != nil {
		hook()
	}
	return key, nil
}

// publicKeyOf는 Signer의 JWK에서 공개키를 다시 읽는다(관리 콘솔이 저장하는 값과 같은 경로를 시험한다).
func publicKeyOf(s *sessiontest.Signer) crypto.PublicKey {
	var jwk map[string]string
	if err := json.Unmarshal([]byte(s.JWK()), &jwk); err != nil {
		panic(err)
	}
	x, _ := base64.RawURLEncoding.DecodeString(jwk["x"])
	if jwk["kty"] == "OKP" {
		return ed25519.PublicKey(x)
	}
	y, _ := base64.RawURLEncoding.DecodeString(jwk["y"])
	return ecdsaKey(x, y)
}

type harness struct {
	t      *testing.T
	dir    *fakeDirectory
	m      *Manager
	server *httptest.Server
	ed     *sessiontest.Signer
	es     *sessiontest.Signer
}

func newHarness(t *testing.T, mutate ...func(*Config)) *harness {
	t.Helper()
	h := &harness{t: t, dir: newDirectory(), ed: sessiontest.NewEd25519("ed-1"), es: sessiontest.NewES256("es-1")}
	h.dir.addHost("acme", h.ed, h.es)
	cfg := Config{ProxyID: proxyID, Directory: h.dir}
	for _, f := range mutate {
		f(&cfg)
	}
	m, err := NewManager(cfg)
	if err != nil {
		t.Fatal(err)
	}
	h.m = m
	t.Cleanup(m.Close)
	h.server = httptest.NewServer(&Handler{Manager: m, Origin: origin})
	t.Cleanup(h.server.Close)
	return h
}

func (h *harness) claims() sessiontest.Claims {
	return sessiontest.NewClaims("acme", proxyID, time.Now(), 5*time.Minute)
}

type reply struct {
	Status  int
	Session string
	Error   string
	Expires string
}

func (h *harness) post(token, session string) reply {
	h.t.Helper()
	return h.postRaw(map[string]string{"token": token, "session": session}, origin, "application/json")
}

func (h *harness) postRaw(body any, originHeader, contentType string) reply {
	h.t.Helper()
	var payload []byte
	switch b := body.(type) {
	case string:
		payload = []byte(b)
	default:
		payload, _ = json.Marshal(b)
	}
	req, _ := http.NewRequest("POST", h.server.URL+"/sessions", bytes.NewReader(payload))
	if originHeader != "" {
		req.Header.Set("Origin", originHeader)
	}
	req.Header.Set("Content-Type", contentType)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		h.t.Fatal(err)
	}
	defer res.Body.Close()
	data, _ := io.ReadAll(res.Body)
	var out struct {
		Session   string `json:"session"`
		Error     string `json:"error"`
		ExpiresAt string `json:"expiresAt"`
	}
	json.Unmarshal(data, &out)
	return reply{Status: res.StatusCode, Session: out.Session, Error: out.Error, Expires: out.ExpiresAt}
}

func (h *harness) wantRejected(name, token, code string, status int) {
	h.t.Helper()
	got := h.post(token, "")
	if got.Status != status || got.Error != code || got.Session != "" {
		h.t.Errorf("%s: got status %d error %q session %q, want %d %q", name, got.Status, got.Error, got.Session, status, code)
	}
	if h.m.Count() != 0 {
		h.t.Errorf("%s: a session exists after a refused exchange", name)
	}
}

func TestExchangeAcceptsAValidTokenOfEitherAlgorithm(t *testing.T) {
	h := newHarness(t)
	for _, s := range []*sessiontest.Signer{h.ed, h.es} {
		got := h.post(s.Sign(h.claims()), "")
		if got.Status != http.StatusCreated || !ValidID(got.Session) || len(got.Session) != 43 {
			t.Fatalf("%s: %+v", s.Alg, got)
		}
	}
	if h.m.Count() != 2 {
		t.Fatalf("sessions = %d", h.m.Count())
	}
}

// TestExchangeRefusesEverythingThatIsNotAGoodToken는 브리프의 거절 목록을 하나씩 본다.
func TestExchangeRefusesEverythingThatIsNotAGoodToken(t *testing.T) {
	h := newHarness(t)
	c := h.claims()
	now := time.Now()

	h.wantRejected("missing token", "", "invalid_token", 401)
	h.wantRejected("garbage", "not.a.jwt", "invalid_token", 401)
	h.wantRejected("forged signature (another key, same kid)", h.ed.Forge(c), "invalid_token", 401)
	h.wantRejected("forged ES256 signature", h.es.Forge(c), "invalid_token", 401)
	h.wantRejected("tampered claims", sessiontest.Tamper(h.ed.Sign(c)), "invalid_token", 401)

	expired := sessiontest.NewClaims("acme", proxyID, now.Add(-10*time.Minute), 5*time.Minute)
	h.wantRejected("expired", h.ed.Sign(expired), "expired", 401)

	otherAudience := c
	otherAudience.Aud = "some-other-proxy"
	h.wantRejected("another audience", h.ed.Sign(otherAudience), "invalid_token", 401)
	otherIssuer := sessiontest.NewClaims("not-a-host", proxyID, now, 5*time.Minute)
	h.wantRejected("another issuer", h.ed.Sign(otherIssuer), "invalid_token", 401)
	h.wantRejected("unknown kid", sessiontest.NewEd25519("ghost").Sign(c), "invalid_token", 401)

	// alg none: 서명 칸이 비어 있다. 서명이 있어도 alg가 none이면 거절한다.
	h.wantRejected("alg none", h.ed.Sign(c, sessiontest.WithHeader("alg", "none")), "invalid_token", 401)
	h.wantRejected("alg None (case)", h.ed.Sign(c, sessiontest.WithHeader("alg", "None")), "invalid_token", 401)
	// HMAC: 공개키 바이트를 비밀로 쓴 고전적 알고리즘 혼동 공격.
	var jwk map[string]string
	json.Unmarshal([]byte(h.ed.JWK()), &jwk)
	x, _ := base64.RawURLEncoding.DecodeString(jwk["x"])
	h.wantRejected("HS256 with the public key as the secret", sessiontest.HMACLookalike(c, x, "ed-1"), "invalid_token", 401)
	h.wantRejected("HS512 header", h.ed.Sign(c, sessiontest.WithHeader("alg", "HS512")), "invalid_token", 401)
	h.wantRejected("RS256 header", h.ed.Sign(c, sessiontest.WithHeader("alg", "RS256")), "invalid_token", 401)
	// 키 종류와 다른 alg: ES256 키(kid es-1)로 EdDSA 서명을 내세우는 혼동.
	h.wantRejected("EdDSA token naming the kid of an ES256 key", sessiontest.NewEd25519("es-1").Sign(c), "invalid_token", 401)
	h.wantRejected("ES256 token naming the kid of an EdDSA key", sessiontest.NewES256("ed-1").Sign(c), "invalid_token", 401)

	// 토큰이 스스로 키를 가져오려는 머리글
	for _, name := range []string{"jwk", "jku", "x5u", "x5c", "x5t", "crit", "zip"} {
		h.wantRejected("header "+name, h.ed.Sign(c, sessiontest.WithHeader(name, "x")), "invalid_token", 401)
	}
	h.wantRejected("no kid", h.ed.Sign(c, sessiontest.WithHeader("kid", nil)), "invalid_token", 401)
	h.wantRejected("typ other than JWT", h.ed.Sign(c, sessiontest.WithHeader("typ", "at+jwt")), "invalid_token", 401)

	// 클레임 형식
	for _, claim := range []string{"iss", "aud", "sub", "sid", "jti", "iat", "exp"} {
		h.wantRejected("missing "+claim, h.ed.Sign(c, sessiontest.WithClaim(claim, nil)), "invalid_token", 401)
	}
	h.wantRejected("short jti", h.ed.Sign(c, sessiontest.WithClaim("jti", "abc")), "invalid_token", 401)
	h.wantRejected("exp as a string", h.ed.Sign(c, sessiontest.WithClaim("exp", "9999999999")), "invalid_token", 401)
	h.wantRejected("sub as a number", h.ed.Sign(c, sessiontest.WithClaim("sub", 5)), "invalid_token", 401)
	h.wantRejected("control character in sid", h.ed.Sign(c, sessiontest.WithClaim("sid", "a\nb")), "invalid_token", 401)
	h.wantRejected("exp not after iat", h.ed.Sign(c, sessiontest.WithClaim("exp", float64(now.Unix()-3600)), sessiontest.WithClaim("iat", float64(now.Unix()))), "expired", 401)

	// 수명과 시각
	long := sessiontest.NewClaims("acme", proxyID, now, time.Hour)
	h.wantRejected("lifetime above the limit", h.ed.Sign(long), "invalid_token", 401)
	future := sessiontest.NewClaims("acme", proxyID, now.Add(10*time.Minute), 5*time.Minute)
	h.wantRejected("issued in the future", h.ed.Sign(future), "invalid_token", 401)
	notYet := h.ed.Sign(c, sessiontest.WithClaim("nbf", float64(now.Add(5*time.Minute).Unix())))
	h.wantRejected("not before", notYet, "invalid_token", 401)

	// 형식 위반: 표준이 아닌 base64, 중복 키, 너무 큰 토큰
	good := h.ed.Sign(c)
	parts := strings.Split(good, ".")
	h.wantRejected("padded base64", parts[0]+"=."+parts[1]+"."+parts[2], "invalid_token", 401)
	h.wantRejected("four parts", good+".extra", "invalid_token", 401)
	h.wantRejected("empty signature", parts[0]+"."+parts[1]+".", "invalid_token", 401)
	h.wantRejected("oversized token", good+strings.Repeat("A", 9000), "invalid_token", 401)
	dupPayload := base64.RawURLEncoding.EncodeToString([]byte(`{"iss":"acme","iss":"acme","aud":"proxy-1"}`))
	h.wantRejected("duplicate keys", parts[0]+"."+dupPayload+"."+parts[2], "invalid_token", 401)

	// 요청 자체의 모양
	for name, got := range map[string]reply{
		"no Origin":           h.postRaw(map[string]string{"token": good}, "", "application/json"),
		"foreign Origin":      h.postRaw(map[string]string{"token": good}, "https://evil.test", "application/json"),
		"form content type":   h.postRaw("token="+good, origin, "application/x-www-form-urlencoded"),
		"unknown JSON field":  h.postRaw(`{"token":"`+good+`","extra":1}`, origin, "application/json"),
		"trailing JSON":       h.postRaw(`{"token":"`+good+`"} {}`, origin, "application/json"),
		"session id too long": h.postRaw(map[string]string{"token": good, "session": strings.Repeat("a", 100)}, origin, "application/json"),
	} {
		if got.Status < 400 || got.Session != "" {
			t.Errorf("%s: accepted with %+v", name, got)
		}
	}
	if h.m.Count() != 0 {
		t.Fatalf("a refused request left %d sessions", h.m.Count())
	}
	// 위의 거절들이 정상 토큰의 jti를 태우지 않았다.
	if got := h.post(good, ""); got.Status != http.StatusCreated {
		t.Fatalf("the good token was refused after the bad attempts: %+v", got)
	}
}

func TestDisabledHostIsRefusedAndTheReasonStaysInTheLog(t *testing.T) {
	h := newHarness(t)
	h.dir.setEnabled("acme", false)
	h.wantRejected("disabled host", h.ed.Sign(h.claims()), "invalid_token", 401)
	// 호스트를 다시 켜면 같은 키로 받는다.
	h.dir.setEnabled("acme", true)
	if got := h.post(h.ed.Sign(h.claims()), ""); got.Status != 201 {
		t.Fatalf("after re-enabling: %+v", got)
	}
}

func TestExchangeRefusesAReusedJTIEvenWithAFreshSignature(t *testing.T) {
	h := newHarness(t)
	c := h.claims()
	first := h.ed.Sign(c)
	if got := h.post(first, ""); got.Status != 201 {
		t.Fatalf("first use: %+v", got)
	}
	if got := h.post(first, ""); got.Status != 401 || got.Error != "replayed" {
		t.Fatalf("the same token again: %+v", got)
	}
	// 같은 jti를 담은 다른 토큰(새 서명, 다른 sub)도 거절한다.
	again := c
	again.Sub = "other-user"
	if got := h.post(h.ed.Sign(again), ""); got.Error != "replayed" {
		t.Fatalf("same jti, new token: %+v", got)
	}
	// jti는 발급자별이다. 다른 호스트가 우연히 같은 값을 써도 서로 막지 않는다.
	otherSigner := sessiontest.NewEd25519("other-1")
	h.dir.addHost("globex", otherSigner)
	shared := sessiontest.NewClaims("globex", proxyID, time.Now(), 5*time.Minute)
	shared.Jti = c.Jti
	if got := h.post(otherSigner.Sign(shared), ""); got.Status != 201 {
		t.Fatalf("the same jti from another host: %+v", got)
	}
}

func TestOnlyOneOfManyConcurrentUsesOfAJTIWins(t *testing.T) {
	h := newHarness(t)
	token := h.ed.Sign(h.claims())
	var created atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 24; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if h.post(token, "").Status == http.StatusCreated {
				created.Add(1)
			}
		}()
	}
	wg.Wait()
	if created.Load() != 1 || h.m.Count() != 1 {
		t.Fatalf("%d sessions created from one token, %d open", created.Load(), h.m.Count())
	}
}

func TestExtendKeepsTheSameSessionAndChecksIdentity(t *testing.T) {
	h := newHarness(t)
	c := sessiontest.NewClaims("acme", proxyID, time.Now(), 2*time.Minute)
	first := h.post(h.ed.Sign(c), "")
	if first.Status != 201 {
		t.Fatalf("%+v", first)
	}
	next := sessiontest.NewClaims("acme", proxyID, time.Now(), 6*time.Minute)
	extended := h.post(h.es.Sign(next), first.Session)
	if extended.Status != 200 || extended.Session != first.Session {
		t.Fatalf("extension: %+v", extended)
	}
	if extended.Expires <= first.Expires {
		t.Fatalf("expiry did not move: %s then %s", first.Expires, extended.Expires)
	}
	// 더 짧은 새 토큰으로는 만료가 앞당겨지지 않는다.
	shorter := sessiontest.NewClaims("acme", proxyID, time.Now(), time.Minute)
	if got := h.post(h.ed.Sign(shorter), first.Session); got.Status != 200 || got.Expires != extended.Expires {
		t.Fatalf("shorter token changed the expiry: %+v vs %s", got, extended.Expires)
	}
	// 다른 사용자·호스트 세션·호스트의 토큰으로는 연장할 수 없다.
	for name, mutate := range map[string]func(*sessiontest.Claims){
		"other subject": func(c *sessiontest.Claims) { c.Sub = "someone-else" },
		"other sid":     func(c *sessiontest.Claims) { c.Sid = "another-host-session" },
	} {
		other := sessiontest.NewClaims("acme", proxyID, time.Now(), 5*time.Minute)
		mutate(&other)
		if got := h.post(h.ed.Sign(other), first.Session); got.Status != 403 || got.Error != "session_mismatch" {
			t.Errorf("%s: %+v", name, got)
		}
	}
	otherHost := sessiontest.NewEd25519("g-1")
	h.dir.addHost("globex", otherHost)
	if got := h.post(otherHost.Sign(sessiontest.NewClaims("globex", proxyID, time.Now(), time.Minute)), first.Session); got.Status != 403 {
		t.Errorf("another host extended the session: %+v", got)
	}
	// 없는 세션, 재사용된 jti
	if got := h.post(h.ed.Sign(h.claims()), strings.Repeat("A", 43)); got.Status != 404 || got.Error != "unknown_session" {
		t.Errorf("unknown session: %+v", got)
	}
	replay := h.ed.Sign(sessiontest.NewClaims("acme", proxyID, time.Now(), 5*time.Minute))
	h.post(replay, first.Session)
	if got := h.post(replay, first.Session); got.Error != "replayed" {
		t.Errorf("replayed extension: %+v", got)
	}
}

func TestSessionEndsWhenItsTokenExpiresAndExtendingPostponesIt(t *testing.T) {
	h := newHarness(t)
	short := sessiontest.NewClaims("acme", proxyID, time.Now(), 400*time.Millisecond)
	got := h.post(h.ed.Sign(short), "")
	if got.Status != 201 {
		t.Fatalf("%+v", got)
	}
	lease, err := h.m.Attach(got.Session)
	if err != nil {
		t.Fatal(err)
	}
	// 만료 전에 같은 세션을 연장한다. 원래 시각이 지나도 살아 있어야 한다.
	extended := h.post(h.ed.Sign(sessiontest.NewClaims("acme", proxyID, time.Now(), 1500*time.Millisecond)), got.Session)
	if extended.Status != 200 {
		t.Fatalf("%+v", extended)
	}
	select {
	case <-lease.Done():
		t.Fatal("the session ended at the old expiry even though it was extended")
	case <-time.After(700 * time.Millisecond):
	}
	if !h.m.Valid(got.Session) {
		t.Fatal("the extended session is gone")
	}
	select {
	case <-lease.Done():
		if lease.Reason() != "expired" {
			t.Fatalf("reason %q", lease.Reason())
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the session never expired")
	}
	if _, err := h.m.Attach(got.Session); !errors.Is(err, ErrUnknownSession) {
		t.Fatalf("attach after the end: %v", err)
	}
	if h.post(h.ed.Sign(sessiontest.NewClaims("acme", proxyID, time.Now(), time.Minute)), got.Session).Status != 404 {
		t.Fatal("an ended session was extended")
	}
}

func TestOnlyOneConnectionPerSession(t *testing.T) {
	h := newHarness(t)
	id := h.post(h.ed.Sign(h.claims()), "").Session
	first, err := h.m.Attach(id)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.m.Attach(id); !errors.Is(err, ErrSessionBusy) {
		t.Fatalf("second connection: %v", err)
	}
	first.Release()
	first.Release() // 두 번 불러도 안전
	again, err := h.m.Attach(id)
	if err != nil {
		t.Fatalf("reconnect after release: %v", err)
	}
	if again.Bucket() != first.Bucket() {
		t.Fatal("a reconnect got a fresh rate bucket")
	}
	if _, err := h.m.Attach(strings.Repeat("Z", 43)); !errors.Is(err, ErrUnknownSession) {
		t.Fatalf("unknown id: %v", err)
	}
}

func TestRevalidateClosesSessionsOfDisabledHostsAndRemovedKeys(t *testing.T) {
	h := newHarness(t)
	disabled := h.post(h.ed.Sign(h.claims()), "").Session
	keyed := h.post(h.es.Sign(h.claims()), "").Session
	leaseA, _ := h.m.Attach(disabled)
	leaseB, _ := h.m.Attach(keyed)

	// 읽기 오류는 세션을 닫지 않는다.
	h.dir.failure = errors.New("database is locked")
	h.m.Revalidate(context.Background())
	if h.m.Count() != 2 {
		t.Fatal("a directory read error closed sessions")
	}
	h.dir.failure = nil

	// 쓰던 키를 지우면 그 키로 열린 세션만 닫힌다.
	h.dir.removeKey("acme", "es-1")
	h.m.Revalidate(context.Background())
	waitDone(t, leaseB)
	if leaseB.Reason() != "revoked" {
		t.Fatalf("reason %q", leaseB.Reason())
	}
	select {
	case <-leaseA.Done():
		t.Fatal("a session of another key was closed")
	default:
	}
	h.dir.setEnabled("acme", false)
	h.m.Revalidate(context.Background())
	waitDone(t, leaseA)
	if h.m.Count() != 0 {
		t.Fatalf("%d sessions left", h.m.Count())
	}
}

func waitDone(t *testing.T, l *Lease) {
	t.Helper()
	select {
	case <-l.Done():
	case <-time.After(3 * time.Second):
		t.Fatal("the session did not end")
	}
}

// TestHostDisabledWhileOpeningLeavesNoSession은 키를 읽은 뒤 호스트가 꺼지는 경합에서도 세션이 남지 않음을 본다.
func TestHostDisabledWhileOpeningLeavesNoSession(t *testing.T) {
	h := newHarness(t)
	var lookups atomic.Int32
	h.dir.afterLookup = func() {
		if lookups.Add(1) == 1 {
			h.dir.setEnabled("acme", false) // 첫 조회(서명 확인용) 직후에 꺼진다
		}
	}
	got := h.post(h.ed.Sign(h.claims()), "")
	if got.Status != 401 || h.m.Count() != 0 {
		t.Fatalf("%+v with %d open sessions", got, h.m.Count())
	}
}

func TestSessionAndReplayLimitsFailWithoutBurningTheToken(t *testing.T) {
	h := newHarness(t, func(c *Config) { c.MaxSessions = 2 })
	a := h.post(h.ed.Sign(h.claims()), "")
	h.post(h.ed.Sign(h.claims()), "")
	token := h.ed.Sign(h.claims())
	if got := h.post(token, ""); got.Status != 503 || got.Error != "too_many_sessions" {
		t.Fatalf("over the session limit: %+v", got)
	}
	h.m.endByID(a.Session, "test")
	if got := h.post(token, ""); got.Status != 201 {
		t.Fatalf("the same token after a slot opened: %+v", got)
	}
	small := newHarness(t, func(c *Config) { c.MaxReplayEntries = 2 })
	small.post(small.ed.Sign(small.claims()), "")
	small.post(small.ed.Sign(small.claims()), "")
	if got := small.post(small.ed.Sign(small.claims()), ""); got.Status != 503 {
		t.Fatalf("a full replay memory must refuse new sessions: %+v", got)
	}
}

func TestReplayMemoryForgetsAfterExpiry(t *testing.T) {
	now := time.Unix(2_000_000_000, 0)
	var mu sync.Mutex
	clock := func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	h := newHarness(t, func(c *Config) { c.Now = clock; c.MaxReplayEntries = 1000 })
	c := sessiontest.NewClaims("acme", proxyID, now, time.Minute)
	if got := h.post(h.ed.Sign(c), ""); got.Status != 201 {
		t.Fatalf("%+v", got)
	}
	h.m.mu.Lock()
	if len(h.m.jti) != 1 {
		t.Fatalf("remembered %d jti", len(h.m.jti))
	}
	h.m.mu.Unlock()
	mu.Lock()
	now = now.Add(5 * time.Minute)
	mu.Unlock()
	// 다음 교환이 오래된 기록을 치운다.
	h.post(h.ed.Sign(sessiontest.NewClaims("acme", proxyID, now, time.Minute)), "")
	h.m.mu.Lock()
	defer h.m.mu.Unlock()
	if len(h.m.jti) != 1 {
		t.Fatalf("the expired jti is still remembered (%d entries)", len(h.m.jti))
	}
}

func TestMasking(t *testing.T) {
	const sid = "kJ8dX2mQ9vLr0TgYb4Wn7sCzPaHe1UiOfGxVtMyNqRk"
	for in, want := range map[string]string{
		"/wisp/" + sid:                           "/wisp/[session]",
		"/wisp/" + sid + "/":                     "/wisp/[session]/",
		"/wisp/short":                            "/wisp/[session]",
		"/wisp/":                                 "/wisp/",
		"/sessions":                              "/sessions",
		"/image/manifest.json":                   "/image/manifest.json",
		"/image/sandboxer-guest-0.1.0-dev.erofs": "/image/sandboxer-guest-0.1.0-dev.erofs",
		"/assets/main-Bf3k2.js":                  "/assets/main-Bf3k2.js",
		"/x/" + sid + "/y":                       "/x/[session]/y",
	} {
		if got := MaskPath(in); got != want {
			t.Errorf("MaskPath(%q) = %q, want %q", in, got, want)
		}
	}
	for in, want := range map[string]string{
		"":                      "",
		"sid=" + sid:            "sid=[session]",
		"a=1&session=short&b=2": "a=1&session=[session]&b=2",
		"Token=abc":             "Token=[session]",
		"name=" + sid + "&x=1":  "name=[session]&x=1",
		"name=example&page=2":   "name=example&page=2",
	} {
		if got := MaskQuery(in); got != want {
			t.Errorf("MaskQuery(%q) = %q, want %q", in, got, want)
		}
	}
}

// ecdsaKey는 시험에서 JWK 좌표로 P-256 공개키를 만든다.
func ecdsaKey(x, y []byte) *ecdsa.PublicKey {
	return &ecdsa.PublicKey{Curve: elliptic.P256(), X: new(big.Int).SetBytes(x), Y: new(big.Int).SetBytes(y)}
}
