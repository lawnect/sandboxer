package admin

import (
	"context"
	"encoding/json"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lawnect/sandboxer/internal/egress"
)

func ptr[T any](v T) *T { return &v }

func baseNetwork() NetworkInput {
	return NetworkInput{AllowedPorts: []int{80, 443}, MaxConnectionsPerSession: 32, MaxNewConnectionsPerSecond: 50}
}

func TestNetworkDefaultsMatchTheEgressDefaults(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	view, err := s.Network(ctx)
	if err != nil {
		t.Fatal(err)
	}
	def := egress.Default()
	if view.UpstreamProxy != nil || len(view.DeniedCIDRs) != 0 || view.MaxConnectionsPerSession != def.MaxStreams || view.MaxNewConnectionsPerSecond != def.NewPerSecond {
		t.Fatalf("default view = %+v, egress default = %+v", view, def)
	}
	if len(view.AllowedPorts) != 2 || view.AllowedPorts[0] != 80 || view.AllowedPorts[1] != 443 {
		t.Fatalf("default ports = %v", view.AllowedPorts)
	}
	policy, err := s.Policy(ctx)
	if err != nil || policy.Upstream != nil || !policy.AllowsPort(443) || policy.AllowsPort(8080) || policy.MaxStreams != def.MaxStreams {
		t.Fatalf("default policy = %+v, %v", policy, err)
	}
}

func TestUpstreamProxyPasswordIsEncryptedAndNeverReturned(t *testing.T) {
	logs := captureLogs(t)
	s, who := newHostFixture(t)
	ctx := context.Background()
	const secret = "proxy-pass-W0rd!"
	in := baseNetwork()
	in.UpstreamProxy = &UpstreamProxyInput{URL: "http://Proxy.example:3128", Username: "svc", Password: ptr(secret)}
	in.DeniedCIDRs = []string{"203.0.113.0/24", "10.1.2.3/8"}
	in.AllowedPorts = []int{8080, 443, 80}
	in.MaxConnectionsPerSession, in.MaxNewConnectionsPerSecond = 8, 20
	view, policy, e := s.UpdateNetwork(ctx, who, in)
	mustOK(t, e)

	// 응답 모양: 암호는 없고 설정 여부만 있다.
	encoded, _ := json.Marshal(view)
	if strings.Contains(string(encoded), secret) {
		t.Fatalf("the API view contains the password: %s", encoded)
	}
	if view.UpstreamProxy == nil || !view.UpstreamProxy.PasswordSet || view.UpstreamProxy.URL != "http://proxy.example:3128" || view.UpstreamProxy.Username != "svc" || view.UpstreamProxy.PasswordUnreadable {
		t.Fatalf("view proxy = %+v", view.UpstreamProxy)
	}
	if strings.Join(view.DeniedCIDRs, ",") != "203.0.113.0/24,10.0.0.0/8" || len(view.AllowedPorts) != 3 || view.AllowedPorts[0] != 80 {
		t.Fatalf("view = %+v", view)
	}

	// 정책에는 평문이 들어 있어 Wisp가 프록시에 인증할 수 있다.
	if policy.Upstream == nil || policy.Upstream.Address != "proxy.example:3128" || policy.Upstream.Username != "svc" || policy.Upstream.Password != secret {
		t.Fatalf("policy upstream = %+v", policy.Upstream)
	}
	if !policy.Denies(netip.MustParseAddr("10.9.9.9")) || policy.Denies(netip.MustParseAddr("198.51.100.1")) || !policy.AllowsPort(8080) || policy.MaxStreams != 8 || policy.NewPerSecond != 20 {
		t.Fatalf("policy = %+v", policy)
	}

	// 저장소 어디에도 평문이 없다: DB 파일(WAL 포함), 설정 값, 변경 기록, 로그.
	var stored string
	if err := s.db.QueryRow("SELECT value FROM settings WHERE key = ?", settingNetwork).Scan(&stored); err != nil || strings.Contains(stored, secret) {
		t.Fatalf("settings value = %q, %v", stored, err)
	}
	if _, err := s.db.Exec("PRAGMA wal_checkpoint(TRUNCATE)"); err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(s.dir)
	for _, entry := range entries {
		if entry.Name() == KeyFile {
			continue
		}
		data, err := os.ReadFile(filepath.Join(s.dir, entry.Name()))
		if err == nil && strings.Contains(string(data), secret) {
			t.Errorf("%s contains the plaintext password", entry.Name())
		}
	}
	page, _ := s.ListAudit(ctx, AuditQuery{Category: "network."})
	if page.Total != 1 {
		t.Fatalf("network audit entries = %d", page.Total)
	}
	auditJSON, _ := json.Marshal(page)
	if strings.Contains(string(auditJSON), secret) || !strings.Contains(string(auditJSON), `"passwordChanged":true`) {
		t.Fatalf("audit = %s", auditJSON)
	}
	if strings.Contains(logs.String(), secret) {
		t.Fatal("the password appears in the logs")
	}

	// 서버를 다시 띄워도 같은 정책이 만들어진다(재시작 뒤 적용).
	s.Close()
	again := openTestStore(t, s.dir, s.clock)
	restored, err := again.Policy(ctx)
	if err != nil || restored.Upstream == nil || restored.Upstream.Password != secret || restored.MaxStreams != 8 {
		t.Fatalf("restored policy = %+v, %v", restored, err)
	}
}

func TestUpstreamProxyPasswordKeepClearAndReplace(t *testing.T) {
	s, who := newHostFixture(t)
	ctx := context.Background()
	set := func(password *string) NetworkView {
		in := baseNetwork()
		in.UpstreamProxy = &UpstreamProxyInput{URL: "http://proxy.example:3128", Username: "svc", Password: password}
		view, _, e := s.UpdateNetwork(ctx, who, in)
		mustOK(t, e)
		return view
	}
	set(ptr("first-password"))
	view := set(nil) // 비워 두면 저장된 암호를 그대로 둔다
	if !view.UpstreamProxy.PasswordSet {
		t.Fatal("omitting the password removed it")
	}
	if p, _ := s.Policy(ctx); p.Upstream.Password != "first-password" {
		t.Fatalf("kept password = %q", p.Upstream.Password)
	}
	set(ptr("second-password"))
	if p, _ := s.Policy(ctx); p.Upstream.Password != "second-password" {
		t.Fatalf("replaced password = %q", p.Upstream.Password)
	}
	view = set(ptr("")) // 빈 문자열은 암호 없음
	if view.UpstreamProxy.PasswordSet {
		t.Fatal("an empty password did not clear it")
	}
	if p, _ := s.Policy(ctx); p.Upstream.Password != "" {
		t.Fatalf("cleared password = %q", p.Upstream.Password)
	}
	// 프록시를 끄면 저장된 암호도 지운다.
	set(ptr("third-password"))
	view, policy, e := s.UpdateNetwork(ctx, who, baseNetwork())
	mustOK(t, e)
	if view.UpstreamProxy != nil || policy.Upstream != nil {
		t.Fatalf("proxy still configured: %+v", view.UpstreamProxy)
	}
	var n int
	if err := s.db.QueryRow("SELECT COUNT(*) FROM secrets").Scan(&n); err != nil || n != 0 {
		t.Fatalf("secrets left after turning the proxy off: %d, %v", n, err)
	}
}

func TestUnreadablePasswordIsFlaggedAndLogged(t *testing.T) {
	logs := captureLogs(t)
	s, who := newHostFixture(t)
	ctx := context.Background()
	in := baseNetwork()
	in.UpstreamProxy = &UpstreamProxyInput{URL: "http://proxy.example:3128", Username: "svc", Password: ptr("pass-pass-pass")}
	_, _, e := s.UpdateNetwork(ctx, who, in)
	mustOK(t, e)
	s.Close()
	if err := os.Remove(filepath.Join(s.dir, KeyFile)); err != nil { // 키를 잃은 상황
		t.Fatal(err)
	}
	again := openTestStore(t, s.dir, s.clock)
	view, err := again.Network(ctx)
	if err != nil || view.UpstreamProxy == nil || !view.UpstreamProxy.PasswordSet || !view.UpstreamProxy.PasswordUnreadable {
		t.Fatalf("view = %+v, %v", view.UpstreamProxy, err)
	}
	policy, err := again.Policy(ctx)
	if err != nil || policy.Upstream == nil || policy.Upstream.Password != "" {
		t.Fatalf("policy = %+v, %v", policy, err)
	}
	if !strings.Contains(logs.String(), "cannot be decrypted") {
		t.Fatalf("the failure was not logged with its cause:\n%s", logs.String())
	}
	// 다시 입력하면 풀린다.
	in.UpstreamProxy.Password = ptr("typed-again-123")
	view2, _, e := again.UpdateNetwork(ctx, who, in)
	mustOK(t, e)
	if view2.UpstreamProxy.PasswordUnreadable {
		t.Fatal("still unreadable after entering it again")
	}
}

func TestNetworkValidation(t *testing.T) {
	s, who := newHostFixture(t)
	ctx := context.Background()
	for name, c := range map[string]struct {
		mutate func(*NetworkInput)
		field  string
		reason string
	}{
		"no ports":         {func(in *NetworkInput) { in.AllowedPorts = nil }, "allowedPorts", "required"},
		"port zero":        {func(in *NetworkInput) { in.AllowedPorts = []int{0} }, "allowedPorts[0]", "port_invalid"},
		"port too big":     {func(in *NetworkInput) { in.AllowedPorts = []int{70000} }, "allowedPorts[0]", "port_invalid"},
		"mail port":        {func(in *NetworkInput) { in.AllowedPorts = []int{443, 25} }, "allowedPorts[1]", "port_blocked"},
		"bad cidr":         {func(in *NetworkInput) { in.DeniedCIDRs = []string{"10.0.0.0/40"} }, "deniedCidrs[0]", "cidr_invalid"},
		"everything":       {func(in *NetworkInput) { in.DeniedCIDRs = []string{"0.0.0.0/0"} }, "deniedCidrs[0]", "cidr_too_broad"},
		"zero streams":     {func(in *NetworkInput) { in.MaxConnectionsPerSession = 0 }, "maxConnectionsPerSession", "out_of_range"},
		"too many streams": {func(in *NetworkInput) { in.MaxConnectionsPerSession = 100000 }, "maxConnectionsPerSession", "out_of_range"},
		"zero rate":        {func(in *NetworkInput) { in.MaxNewConnectionsPerSecond = 0 }, "maxNewConnectionsPerSecond", "out_of_range"},
		"https proxy":      {func(in *NetworkInput) { in.UpstreamProxy = &UpstreamProxyInput{URL: "https://p.example:3128"} }, "upstreamProxy.url", "proxy_url_scheme"},
		"proxy no port":    {func(in *NetworkInput) { in.UpstreamProxy = &UpstreamProxyInput{URL: "http://p.example"} }, "upstreamProxy.url", "proxy_url_port"},
		"colon user": {func(in *NetworkInput) {
			in.UpstreamProxy = &UpstreamProxyInput{URL: "http://p.example:1", Username: "a:b"}
		}, "upstreamProxy.username", "bad_format"},
		"newline password": {func(in *NetworkInput) {
			in.UpstreamProxy = &UpstreamProxyInput{URL: "http://p.example:1", Password: ptr("a\nb")}
		}, "upstreamProxy.password", "bad_format"},
	} {
		in := baseNetwork()
		c.mutate(&in)
		_, _, e := s.UpdateNetwork(ctx, who, in)
		if e == nil || e.Status != 422 || e.Field != c.field || e.Reason != c.reason {
			t.Errorf("%s: error = %+v, want 422 %s/%s", name, e, c.field, c.reason)
		}
	}
	// 거절된 저장은 아무것도 바꾸지 않는다.
	if page, _ := s.ListAudit(ctx, AuditQuery{Category: "network."}); page.Total != 0 {
		t.Fatalf("refused saves were recorded (%d)", page.Total)
	}
	view, _ := s.Network(ctx)
	if view.MaxConnectionsPerSession != 32 {
		t.Fatalf("a refused save changed the settings: %+v", view)
	}
}

func TestNetworkNoOpSaveIsNotRecorded(t *testing.T) {
	s, who := newHostFixture(t)
	ctx := context.Background()
	in := baseNetwork()
	in.DeniedCIDRs = []string{"192.0.2.0/24"}
	_, _, e := s.UpdateNetwork(ctx, who, in)
	mustOK(t, e)
	_, _, e = s.UpdateNetwork(ctx, who, in)
	mustOK(t, e)
	page, _ := s.ListAudit(ctx, AuditQuery{Category: "network."})
	if page.Total != 1 {
		t.Fatalf("network audit entries = %d, want 1", page.Total)
	}
	in.AllowedPorts = []int{443}
	_, _, e = s.UpdateNetwork(ctx, who, in)
	mustOK(t, e)
	page, _ = s.ListAudit(ctx, AuditQuery{Category: "network."})
	changed, _ := page.Entries[0].Detail["changed"].([]any)
	if page.Total != 2 || len(changed) != 1 || changed[0] != "allowedPorts" {
		t.Fatalf("audit = %+v", page.Entries[0])
	}
}
