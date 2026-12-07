package admin

import (
	"context"
	"errors"
	"testing"
)

func TestLaunchURLsMustSitOnAllowedOrigins(t *testing.T) {
	origins := []string{"https://docs.example.com", "http://127.0.0.1:18125"}
	for _, tc := range []struct {
		name, authorize, websocket, reason string
	}{
		{"ok", "https://docs.example.com/sandbox/authorize", "wss://docs.example.com/sandbox/ws", ""},
		{"default ports are the same origin", "https://docs.example.com:443/a", "wss://docs.example.com:443/w", ""},
		{"loopback may be plain", "http://127.0.0.1:18125/authorize", "ws://127.0.0.1:18125/ws", ""},
		{"authorize on another origin", "https://evil.example/a", "wss://docs.example.com/w", "launch_url_origin"},
		{"websocket on another origin", "https://docs.example.com/a", "wss://evil.example/w", "launch_url_origin"},
		{"websocket on another port", "https://docs.example.com/a", "wss://docs.example.com:8443/w", "launch_url_origin"},
		{"plain websocket to a real name", "https://docs.example.com/a", "ws://docs.example.com/w", "launch_url_scheme"},
		{"https websocket", "https://docs.example.com/a", "https://docs.example.com/w", "launch_url_scheme"},
		{"plain authorize to a real name", "http://docs.example.com/a", "wss://docs.example.com/w", "launch_url_scheme"},
		{"credentials", "https://user:pw@docs.example.com/a", "wss://docs.example.com/w", "launch_url_format"},
		{"fragment", "https://docs.example.com/a#x", "wss://docs.example.com/w", "launch_url_format"},
		{"empty authorize", "", "wss://docs.example.com/w", "required"},
		{"empty websocket", "https://docs.example.com/a", " ", "required"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, _, e := normalizeLaunchURLs(origins, tc.authorize, tc.websocket)
			if tc.reason == "" {
				mustOK(t, e)
				return
			}
			mustFailWith(t, e, 422, "invalid_value", tc.reason)
		})
	}
}

func TestOriginsAcceptPlainHTTPOnlyForLoopback(t *testing.T) {
	for _, ok := range []string{"http://127.0.0.1:8080", "http://localhost:3000", "http://[::1]:9000", "https://example.com"} {
		if _, e := normalizeOrigin("origins[0]", ok); e != nil {
			t.Errorf("%s: %v", ok, e)
		}
	}
	for _, bad := range []string{"http://example.com", "http://192.168.1.5", "http://10.0.0.1:80", "ftp://localhost"} {
		if _, e := normalizeOrigin("origins[0]", bad); e == nil {
			t.Errorf("%s was accepted", bad)
		}
	}
	// 기본 포트 표기는 걷어 낸다.
	if got, _ := normalizeOrigin("o", "http://localhost:80"); got != "http://localhost" {
		t.Errorf("http default port = %q", got)
	}
	if got, _ := normalizeOrigin("o", "https://example.com:443"); got != "https://example.com" {
		t.Errorf("https default port = %q", got)
	}
}

func TestPublicHostShowsOnlyLaunchableHosts(t *testing.T) {
	s, who := newHostFixture(t)
	ctx := context.Background()
	version := s.HostsVersion()
	_, e := s.CreateHost(ctx, who, HostInput{
		ID: "docs-site", Name: "Docs site", Origins: []string{"https://docs.example.com"},
		AuthorizeURL: "https://docs.example.com/a", WebSocketURL: "wss://docs.example.com/w",
	})
	mustOK(t, e)
	if s.HostsVersion() == version {
		t.Fatal("creating a host did not change the settings version")
	}
	got, err := s.PublicHost(ctx, "docs-site")
	if err != nil || got.Name != "Docs site" || got.AuthorizeURL != "https://docs.example.com/a" || got.WebSocketURL != "wss://docs.example.com/w" {
		t.Fatalf("PublicHost = %+v, %v", got, err)
	}
	if _, err := s.PublicHost(ctx, "missing"); !errors.Is(err, ErrNotLaunchable) {
		t.Fatalf("a missing host: %v", err)
	}
	origins, err := s.WebSocketOrigins(ctx)
	if err != nil || len(origins) != 1 || origins[0] != "wss://docs.example.com" {
		t.Fatalf("WebSocketOrigins = %v, %v", origins, err)
	}
	// 꺼진 호스트는 없는 호스트와 같은 답이고, 연결 허용 출처에서도 빠진다.
	_, e = s.UpdateHost(ctx, who, "docs-site", HostUpdate{Name: "Docs site", Origins: []string{"https://docs.example.com"}, AuthorizeURL: "https://docs.example.com/a", WebSocketURL: "wss://docs.example.com/w", Enabled: false})
	mustOK(t, e)
	if _, err := s.PublicHost(ctx, "docs-site"); !errors.Is(err, ErrNotLaunchable) {
		t.Fatalf("a disabled host: %v", err)
	}
	if origins, _ := s.WebSocketOrigins(ctx); len(origins) != 0 {
		t.Fatalf("a disabled host still opens connections: %v", origins)
	}
	// 시작 주소를 채우기 전에 만들어진 호스트(옛 판)는 열 수 없다.
	if _, err := s.db.ExecContext(ctx, "UPDATE hosts SET enabled = 1, authorize_url = '', websocket_url = ''"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.PublicHost(ctx, "docs-site"); !errors.Is(err, ErrNotLaunchable) {
		t.Fatalf("a host without launch addresses: %v", err)
	}
}
