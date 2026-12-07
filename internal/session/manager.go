package session

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/lawnect/sandboxer/internal/egress"
)

// 호스트 저장소가 돌려주는 오류. 서명 전의 이 오류들은 클라이언트에는 모두 같은 거절로 보인다.
var (
	ErrUnknownHost  = errors.New("unknown host")
	ErrHostDisabled = errors.New("host is disabled")
	ErrUnknownKey   = errors.New("unknown key")
)

// 세션을 쓸 수 없는 이유다.
var (
	ErrUnknownSession = errors.New("unknown or ended proxy session")
	ErrSessionBusy    = errors.New("this proxy session already has a Wisp connection")
)

// Key는 호스트가 올려 둔 검증용 공개키다.
type Key struct {
	Algorithm string // EdDSA 또는 ES256
	Public    crypto.PublicKey
}

// Directory는 호스트와 그 공개키를 찾는 저장소다. 오프라인이어야 한다(외부 호출 없음).
// 호스트가 없거나 꺼졌거나 키가 없으면 위의 오류를 돌려주고, 저장소를 못 읽으면 다른 오류를 돌려준다.
type Directory interface {
	Key(ctx context.Context, hostID, kid string) (Key, error)
}

// Config는 [Manager]의 설정이다.
type Config struct {
	// ProxyID는 JWT의 aud가 가리켜야 하는 이 프록시의 id다.
	ProxyID   string
	Directory Directory
	// MaxLifetime은 exp와 iat의 간격, 그리고 지금부터 exp까지의 상한이다. 기본 10분.
	MaxLifetime time.Duration
	// Leeway는 시계 차이로 iat가 미래로 보이는 것을 봐주는 폭이다. 기본 30초.
	Leeway time.Duration
	// MaxSessions는 동시에 열 수 있는 세션 수다. 기본 10000.
	MaxSessions int
	// MaxReplayEntries는 기억하는 jti 수의 상한이다. 가득 차면 새 세션을 받지 않는다. 기본 200000.
	MaxReplayEntries int
	Now              func() time.Time
}

// Rejection은 교환 요청을 거절한 이유다. Reason은 서버 로그용이고 클라이언트에는 Code만 간다.
type Rejection struct {
	Status int
	Code   string
	Reason string
	// Issuer와 KID는 로그용이다. 서명 전의 값이라 믿을 수 없는 문자열일 수 있다.
	Issuer, KID string
}

func (r *Rejection) Error() string { return r.Code + ": " + r.Reason }

func reject(status int, code, reason string) *Rejection {
	return &Rejection{Status: status, Code: code, Reason: reason}
}

// Result는 교환 결과다.
type Result struct {
	ID        string
	ExpiresAt time.Time
	// Created는 새 세션이면 true, 기존 세션을 연장했으면 false다.
	Created bool
}

type session struct {
	id, label  string
	host       string
	subject    string
	hostSid    string
	kid        string
	expires    time.Time
	timer      *time.Timer
	done       chan struct{}
	reason     string
	ended      bool
	attached   bool
	bucket     egress.Bucket
	openedAt   time.Time
	extensions int
}

// Manager는 프록시 세션과 jti 기억을 가진다.
type Manager struct {
	cfg Config

	mu            sync.Mutex
	sessions      map[string]*session
	jti           map[string]time.Time
	lastPurge     time.Time
	lastFullPurge time.Time
	closed        bool
}

// NewManager는 설정의 빈 값을 기본값으로 채워 Manager를 만든다.
func NewManager(cfg Config) (*Manager, error) {
	if cfg.ProxyID == "" || cfg.Directory == nil {
		return nil, errors.New("a proxy ID and a host directory are required")
	}
	if cfg.MaxLifetime == 0 {
		cfg.MaxLifetime = 10 * time.Minute
	}
	if cfg.Leeway == 0 {
		cfg.Leeway = 30 * time.Second
	}
	if cfg.MaxSessions == 0 {
		cfg.MaxSessions = 10000
	}
	if cfg.MaxReplayEntries == 0 {
		cfg.MaxReplayEntries = 200000
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	return &Manager{cfg: cfg, sessions: map[string]*session{}, jti: map[string]time.Time{}}, nil
}

// Count는 지금 열린 세션 수다.
func (m *Manager) Count() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.sessions)
}

func newID() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// label은 세션 id에서 되짚을 수 없는 로그용 별칭이다.
func label(id string) string {
	sum := sha256.Sum256([]byte("sandboxer-session-label:" + id))
	return hex.EncodeToString(sum[:4])
}

// Exchange는 토큰을 검증해 세션을 새로 열거나(existing이 비었을 때) 기존 세션을 연장한다.
// 연장은 같은 호스트·사용자·호스트 세션(iss·sub·sid)의 새 토큰으로만 된다.
func (m *Manager) Exchange(ctx context.Context, token, existing string) (Result, *Rejection) {
	p, err := parseToken(token)
	if err != nil {
		return Result{}, reject(http.StatusUnauthorized, "invalid_token", err.Error())
	}
	rej := func(r *Rejection) (Result, *Rejection) {
		r.Issuer, r.KID = clip(p.claims.Iss), clip(p.kid)
		return Result{}, r
	}
	if !hostPattern.MatchString(p.claims.Iss) {
		return rej(reject(http.StatusUnauthorized, "invalid_token", "the issuer is missing or malformed"))
	}
	key, err := m.cfg.Directory.Key(ctx, p.claims.Iss, p.kid)
	switch {
	case errors.Is(err, ErrUnknownHost), errors.Is(err, ErrHostDisabled), errors.Is(err, ErrUnknownKey):
		// 서명 전이므로 클라이언트에는 이유를 구별해 알리지 않는다. 호스트 id가 있는지 알아내는 데 쓰이지 않게 한다.
		return rej(reject(http.StatusUnauthorized, "invalid_token", err.Error()))
	case err != nil:
		return rej(reject(http.StatusServiceUnavailable, "unavailable", "the host directory could not be read: "+err.Error()))
	case key.Algorithm != p.alg:
		return rej(reject(http.StatusUnauthorized, "invalid_token", fmt.Sprintf("the token says %s but the stored key is %s", p.alg, key.Algorithm)))
	}
	if err := verifySignature(p.alg, key.Public, p.signingText, p.signature); err != nil {
		return rej(reject(http.StatusUnauthorized, "invalid_token", err.Error()))
	}
	now := m.cfg.Now()
	claims, r := m.checkClaims(p, now)
	if r != nil {
		return rej(r)
	}
	result, r := m.admit(claims, existing, now)
	if r != nil {
		return rej(r)
	}
	// 키를 읽은 뒤 호스트를 끄거나 키를 지웠을 수 있다. 요청 취소에 영향을 받지 않도록 분리된 짧은 문맥으로 다시 확인한다.
	recheckCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if _, err := m.cfg.Directory.Key(recheckCtx, claims.Issuer, claims.KID); errors.Is(err, ErrUnknownHost) || errors.Is(err, ErrHostDisabled) || errors.Is(err, ErrUnknownKey) {
		m.endByID(result.ID, "revoked")
		return rej(reject(http.StatusUnauthorized, "invalid_token", "the host or key was revoked while the session was being opened: "+err.Error()))
	}
	return result, nil
}

// checkClaims는 서명이 맞은 토큰의 클레임을 확인한다.
func (m *Manager) checkClaims(p *parsed, now time.Time) (Claims, *Rejection) {
	invalid := func(reason string, args ...any) (Claims, *Rejection) {
		return Claims{}, reject(http.StatusUnauthorized, "invalid_token", fmt.Sprintf(reason, args...))
	}
	c := p.claims
	aud, err := audiences(c.Aud)
	if err != nil {
		return invalid("%v", err)
	}
	if !slices.Contains(aud, m.cfg.ProxyID) {
		return invalid("the audience %v does not name this proxy (%q)", aud, m.cfg.ProxyID)
	}
	if err := checkOpaque("sub", c.Sub, 1); err != nil {
		return invalid("%v", err)
	}
	if err := checkOpaque("sid", c.Sid, 1); err != nil {
		return invalid("%v", err)
	}
	if err := checkOpaque("jti", c.Jti, 8); err != nil || len(c.Jti) > 128 {
		return invalid("the \"jti\" claim must be 8 to 128 printable characters")
	}
	iat, err := numericDate("iat", c.Iat)
	if err != nil {
		return invalid("%v", err)
	}
	exp, err := numericDate("exp", c.Exp)
	if err != nil {
		return invalid("%v", err)
	}
	if len(c.Nbf) != 0 && string(c.Nbf) != "null" {
		nbf, err := numericDate("nbf", c.Nbf)
		if err != nil {
			return invalid("%v", err)
		}
		if nbf.After(now.Add(m.cfg.Leeway)) {
			return invalid("the token is not valid yet (nbf)")
		}
	}
	switch {
	case !now.Before(exp):
		return Claims{}, reject(http.StatusUnauthorized, "expired", fmt.Sprintf("the token expired %s ago", now.Sub(exp).Round(time.Millisecond)))
	case iat.After(now.Add(m.cfg.Leeway)):
		return invalid("the token was issued in the future (clock skew over %s)", m.cfg.Leeway)
	case !exp.After(iat):
		return invalid("exp is not after iat")
	case exp.Sub(iat) > m.cfg.MaxLifetime:
		return invalid("the token lives %s, longer than the %s limit", exp.Sub(iat).Round(time.Second), m.cfg.MaxLifetime)
	case exp.Sub(now) > m.cfg.MaxLifetime+m.cfg.Leeway:
		return invalid("exp is %s ahead, beyond the %s limit", exp.Sub(now).Round(time.Second), m.cfg.MaxLifetime)
	}
	return Claims{Issuer: c.Iss, Subject: c.Sub, SessionID: c.Sid, JWTID: c.Jti, KID: p.kid, IssuedAt: iat, Expires: exp}, nil
}

// admit은 jti를 기억하고 세션을 열거나 연장한다. 확인과 기록이 한 번의 잠금 안에서 끝나므로 같은 jti를 동시에 보내도 하나만 받는다.
func (m *Manager) admit(c Claims, existing string, now time.Time) (Result, *Rejection) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return Result{}, reject(http.StatusServiceUnavailable, "unavailable", "the proxy is shutting down")
	}
	m.purgeLocked(now)
	replayKey := c.Issuer + "\x00" + c.JWTID
	if _, used := m.jti[replayKey]; used {
		return Result{}, reject(http.StatusUnauthorized, "replayed", "this jti was already used")
	}
	if len(m.jti) >= m.cfg.MaxReplayEntries {
		return Result{}, reject(http.StatusServiceUnavailable, "unavailable", "the replay memory is full, so no new session can be accepted safely")
	}
	if existing != "" {
		s := m.sessions[existing]
		switch {
		case s == nil:
			return Result{}, reject(http.StatusNotFound, "unknown_session", "the session to extend does not exist or has ended")
		case s.host != c.Issuer || s.subject != c.Subject || s.hostSid != c.SessionID:
			return Result{}, reject(http.StatusForbidden, "session_mismatch", "the token's issuer, subject or sid differs from the session it extends")
		}
		m.jti[replayKey] = c.Expires.Add(m.cfg.Leeway)
		s.kid = c.KID
		s.extensions++
		if c.Expires.After(s.expires) {
			s.expires = c.Expires
			s.timer.Reset(c.Expires.Sub(now))
		}
		return Result{ID: s.id, ExpiresAt: s.expires, Created: false}, nil
	}
	if len(m.sessions) >= m.cfg.MaxSessions {
		return Result{}, reject(http.StatusServiceUnavailable, "too_many_sessions", fmt.Sprintf("the limit of %d open sessions is reached", m.cfg.MaxSessions))
	}
	id, err := newID()
	if err != nil {
		return Result{}, reject(http.StatusInternalServerError, "unavailable", "could not create a random session id: "+err.Error())
	}
	s := &session{id: id, label: label(id), host: c.Issuer, subject: c.Subject, hostSid: c.SessionID, kid: c.KID, expires: c.Expires, done: make(chan struct{}), openedAt: now}
	s.timer = time.AfterFunc(c.Expires.Sub(now), func() { m.expire(s) })
	m.sessions[id] = s
	m.jti[replayKey] = c.Expires.Add(m.cfg.Leeway)
	slog.Info("proxy session opened", "session", s.label, "host", s.host, "expiresIn", c.Expires.Sub(now).Round(time.Second))
	return Result{ID: id, ExpiresAt: s.expires, Created: true}, nil
}

// purgeLocked는 만료된 jti 기록을 지운다. 비용을 줄이려고 30초에 한 번, 가득 찼을 때는 최대 초당 한 번만 전체 훑기를 한다.
func (m *Manager) purgeLocked(now time.Time) {
	full := len(m.jti) >= m.cfg.MaxReplayEntries
	if now.Sub(m.lastPurge) < 30*time.Second && (!full || now.Sub(m.lastFullPurge) < time.Second) {
		return
	}
	m.lastPurge = now
	if full {
		m.lastFullPurge = now
	}
	for key, until := range m.jti {
		if !now.Before(until) {
			delete(m.jti, key)
		}
	}
}

// expire는 만료 타이머가 부른다. 그 사이 연장됐다면 남은 시간으로 타이머를 다시 건다.
func (m *Manager) expire(s *session) {
	m.mu.Lock()
	if s.ended {
		m.mu.Unlock()
		return
	}
	if remaining := s.expires.Sub(m.cfg.Now()); remaining > 0 {
		s.timer.Reset(remaining)
		m.mu.Unlock()
		return
	}
	m.endLocked(s, "expired")
	m.mu.Unlock()
}

func (m *Manager) endByID(id, reason string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if s := m.sessions[id]; s != nil {
		m.endLocked(s, reason)
	}
}

func (m *Manager) endLocked(s *session, reason string) {
	if s.ended {
		return
	}
	s.ended, s.reason = true, reason
	delete(m.sessions, s.id)
	s.timer.Stop()
	close(s.done)
	slog.Info("proxy session closed", "session", s.label, "host", s.host, "reason", reason,
		"lasted", m.cfg.Now().Sub(s.openedAt).Round(time.Second), "extensions", s.extensions)
}

// Revalidate는 열린 세션의 호스트가 아직 쓸 수 있는지 다시 본다. 호스트를 끄거나 지웠거나, 세션이 쓰던 키를 지웠다면 그 세션을 닫는다.
// 저장소를 읽지 못한 호스트의 세션은 건드리지 않는다(읽기 오류로 세션을 날리지 않는다).
func (m *Manager) Revalidate(ctx context.Context) {
	type pair struct{ host, kid string }
	m.mu.Lock()
	byPair := map[pair][]string{}
	for id, s := range m.sessions {
		byPair[pair{s.host, s.kid}] = append(byPair[pair{s.host, s.kid}], id)
	}
	m.mu.Unlock()
	for p, ids := range byPair {
		_, err := m.cfg.Directory.Key(ctx, p.host, p.kid)
		switch {
		case err == nil:
		case errors.Is(err, ErrUnknownHost), errors.Is(err, ErrHostDisabled):
			slog.Info("closing proxy sessions after a host change", "host", p.host, "kid", p.kid, "reason", err, "sessions", len(ids))
			m.endForHost(p.host, "revoked")
		case errors.Is(err, ErrUnknownKey):
			slog.Info("closing proxy sessions after a host change", "host", p.host, "kid", p.kid, "reason", err, "sessions", len(ids))
			for _, id := range ids {
				// 그 사이 새 키로 연장된 세션은 닫지 않는다.
				m.endIfStillUses(id, p.kid, "revoked")
			}
		default:
			slog.Warn("could not recheck a host while sessions are open; keeping them", "host", p.host, "error", err)
		}
	}
}

func (m *Manager) endForHost(host, reason string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, s := range m.sessions {
		if s.host == host {
			m.endLocked(s, reason)
		}
	}
}

func (m *Manager) endIfStillUses(id, kid, reason string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if s := m.sessions[id]; s != nil && s.kid == kid {
		m.endLocked(s, reason)
	}
}

// Valid는 id가 열린 세션인지 본다(게스트 DNS 요청 확인용).
func (m *Manager) Valid(id string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.sessions[id] != nil
}

// Lease는 세션 하나에 붙은 Wisp 연결이 쥐는 표다. 세션은 연결이 끊겨도 만료까지 남아 다시 붙을 수 있다.
type Lease struct {
	m    *Manager
	s    *session
	once sync.Once
}

// Attach는 id 세션에 Wisp 연결을 붙인다. 세션 하나에는 한 번에 연결 하나만 붙는다.
func (m *Manager) Attach(id string) (*Lease, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.sessions[id]
	switch {
	case s == nil:
		return nil, ErrUnknownSession
	case s.attached:
		return nil, ErrSessionBusy
	}
	s.attached = true
	return &Lease{m: m, s: s}, nil
}

// Done은 세션이 끝나면 닫힌다.
func (l *Lease) Done() <-chan struct{} { return l.s.done }

// Reason은 세션이 끝난 이유(expired, revoked, shutdown)다. Done이 닫힌 뒤에 읽는다.
func (l *Lease) Reason() string { return l.s.reason }

// Bucket은 세션의 새 연결 속도 통이다.
func (l *Lease) Bucket() *egress.Bucket { return &l.s.bucket }

// Label은 로그용 별칭이다.
func (l *Lease) Label() string { return l.s.label }

// Release는 연결이 끝났음을 알린다. 여러 번 불러도 한 번만 한다.
func (l *Lease) Release() {
	l.once.Do(func() {
		l.m.mu.Lock()
		defer l.m.mu.Unlock()
		l.s.attached = false
	})
}

// Close는 모든 세션을 닫고 새 교환을 받지 않는다.
func (m *Manager) Close() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.closed = true
	for _, s := range m.sessions {
		m.endLocked(s, "shutdown")
	}
}

// ValidID는 세션 id로 쓸 수 있는 모양인지 본다(길이와 문자). 모양이 틀리면 저장소를 찾아볼 필요도 없다.
func ValidID(id string) bool {
	if len(id) < 20 || len(id) > 64 {
		return false
	}
	return !strings.ContainsFunc(id, func(r rune) bool {
		return !(r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-' || r == '_')
	})
}
