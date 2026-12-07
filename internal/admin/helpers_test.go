package admin

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"io"
	"log/slog"
	"os"
	"sync"
	"testing"
	"time"
)

func TestMain(m *testing.M) {
	// 시험 출력이 로그로 넘치지 않게 기본 로거를 끈다. 로그를 확인하는 시험은 captureLogs를 쓴다.
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	os.Exit(m.Run())
}

// 시험에서는 argon2 비용을 최소로 낮춘다(운영 값은 DefaultPasswordParams).
var fastParams = PasswordParams{Time: 1, Memory: 8, Threads: 1}

const (
	testPassword  = "correct horse battery"
	testPassword2 = "another long passphrase"
)

// fakeClock은 시험이 직접 흘리는 시계다.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func newClock() *fakeClock { return &fakeClock{t: time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)} }

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

type testStore struct {
	*Store
	clock *fakeClock
	dir   string
}

func newTestStore(t *testing.T) *testStore {
	t.Helper()
	return openTestStore(t, t.TempDir(), newClock())
}

func openTestStore(t *testing.T, dir string, clock *fakeClock) *testStore {
	t.Helper()
	params := fastParams
	s, err := Open(dir, Options{Now: clock.Now, PasswordParams: &params})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	return &testStore{Store: s, clock: clock, dir: s.Dir()}
}

// logBuffer는 시험 동안의 slog 출력을 모은다.
type logBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *logBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *logBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

// captureLogs는 기본 로거를 시험용으로 바꾸고 끝나면 되돌린다. 병렬 시험에서는 쓰지 않는다.
func captureLogs(t *testing.T) *logBuffer {
	t.Helper()
	out := &logBuffer{}
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(out, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(previous) })
	return out
}

// firstAdmin은 설정 코드를 읽어 첫 관리자를 만든다.
func (s *testStore) firstAdmin(t *testing.T, name, password string) Admin {
	t.Helper()
	ctx := context.Background()
	path, err := s.PrepareSetupCode(ctx)
	if err != nil || path == "" {
		t.Fatalf("PrepareSetupCode = %q, %v", path, err)
	}
	code := readFile(t, path)
	admin, perr := s.Setup(ctx, code, name, password, Actor{IP: "192.0.2.1"})
	if perr != nil {
		t.Fatalf("Setup: %v", perr)
	}
	return admin
}

func (s *testStore) login(t *testing.T, name, password string) Session {
	t.Helper()
	session, e := s.Login(context.Background(), name, password, Actor{IP: "192.0.2.1"})
	if e != nil {
		t.Fatalf("Login(%s): %v", name, e)
	}
	return session
}

func (s *testStore) actor(admin Admin) Actor {
	return Actor{ID: admin.ID, Name: admin.Name, IP: "192.0.2.1"}
}

func mustFailWith(t *testing.T, e *Error, status int, code, reason string) {
	t.Helper()
	if e == nil {
		t.Fatalf("expected an error %d %s/%s, got success", status, code, reason)
	}
	if e.Status != status || e.Code != code || (reason != "" && e.Reason != reason) {
		t.Fatalf("error = %d %s/%s (%s), want %d %s/%s", e.Status, e.Code, e.Reason, e.Message, status, code, reason)
	}
}

func mustOK(t *testing.T, e *Error) {
	t.Helper()
	if e != nil {
		t.Fatalf("unexpected error: %v", e)
	}
}

// 시험용 키 만들기

func edJWK(t *testing.T, extra map[string]any) string {
	t.Helper()
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	m := map[string]any{"kty": "OKP", "crv": "Ed25519", "x": base64.RawURLEncoding.EncodeToString(pub)}
	for k, v := range extra {
		m[k] = v
	}
	b, _ := json.Marshal(m)
	return string(b)
}

func esJWK(t *testing.T, extra map[string]any) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	m := map[string]any{"kty": "EC", "crv": "P-256",
		"x": base64.RawURLEncoding.EncodeToString(key.X.FillBytes(make([]byte, 32))),
		"y": base64.RawURLEncoding.EncodeToString(key.Y.FillBytes(make([]byte, 32)))}
	for k, v := range extra {
		m[k] = v
	}
	b, _ := json.Marshal(m)
	return string(b)
}

func edPEM(t *testing.T) string {
	t.Helper()
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}))
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
