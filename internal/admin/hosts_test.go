package admin

import (
	"context"
	"strings"
	"testing"
)

func newHostFixture(t *testing.T) (*testStore, Actor) {
	t.Helper()
	s := newTestStore(t)
	owner := s.firstAdmin(t, "owner", testPassword)
	return s, s.actor(owner)
}

func TestHostLifecycleWithKeysAndAudit(t *testing.T) {
	s, who := newHostFixture(t)
	ctx := context.Background()
	enabled := true
	host, e := s.CreateHost(ctx, who, HostInput{
		ID: "docs-site", Name: "Docs site", Enabled: &enabled,
		Origins:      []string{"https://Docs.example.com", "https://staging.example.com:8443"},
		AuthorizeURL: "https://docs.example.com/sandboxer/authorize", WebSocketURL: "wss://docs.example.com/sandboxer/ws",
		Keys: []KeyInput{{KID: "ed-1", PublicKey: edJWK(t, nil)}, {PublicKey: esJWK(t, map[string]any{"kid": "es-1"})}},
	})
	mustOK(t, e)
	if host.ID != "docs-site" || !host.Enabled || len(host.Keys) != 2 || host.Origins[0] != "https://docs.example.com" {
		t.Fatalf("host = %+v", host)
	}
	if host.Keys[0].KID != "ed-1" || host.Keys[0].Algorithm != AlgEdDSA || host.Keys[1].KID != "es-1" || host.Keys[1].Algorithm != AlgES256 {
		t.Fatalf("keys = %+v", host.Keys)
	}

	// 목록과 단건
	hosts, err := s.ListHosts(ctx)
	if err != nil || len(hosts) != 1 || len(hosts[0].Keys) != 2 {
		t.Fatalf("ListHosts = %+v, %v", hosts, err)
	}
	if total, enabledCount, err := s.CountHosts(ctx); err != nil || total != 1 || enabledCount != 1 {
		t.Fatalf("CountHosts = %d, %d, %v", total, enabledCount, err)
	}
	_, e = s.GetHost(ctx, "missing")
	mustFailWith(t, e, 404, "not_found", "")

	// 같은 ID를 다시 만들 수 없다.
	_, e = s.CreateHost(ctx, who, HostInput{ID: "docs-site", Name: "Again", Origins: []string{"https://x.example"}, AuthorizeURL: "https://x.example/a", WebSocketURL: "wss://x.example/w"})
	mustFailWith(t, e, 409, "conflict", "host_id_taken")

	// 고치기: 바뀐 칸만 기록한다. 바뀐 것이 없으면 기록하지 않는다.
	before, _ := s.ListAudit(ctx, AuditQuery{Category: "host."})
	same, e := s.UpdateHost(ctx, who, "docs-site", HostUpdate{Name: "Docs site", Origins: host.Origins, AuthorizeURL: host.AuthorizeURL, WebSocketURL: host.WebSocketURL, Enabled: true})
	mustOK(t, e)
	if same.UpdatedAt != host.UpdatedAt {
		t.Error("updated_at moved without a change")
	}
	if after, _ := s.ListAudit(ctx, AuditQuery{Category: "host."}); after.Total != before.Total {
		t.Fatal("a no-op update was recorded")
	}
	s.clock.Advance(1000000000)
	updated, e := s.UpdateHost(ctx, who, "docs-site", HostUpdate{Name: "Documentation", Origins: []string{"https://docs.example.com"}, AuthorizeURL: host.AuthorizeURL, WebSocketURL: host.WebSocketURL, Enabled: false})
	mustOK(t, e)
	if updated.Name != "Documentation" || updated.Enabled || len(updated.Origins) != 1 || updated.UpdatedAt == host.UpdatedAt {
		t.Fatalf("updated = %+v", updated)
	}
	if len(updated.Keys) != 2 {
		t.Fatal("an update dropped the keys")
	}
	_, e = s.UpdateHost(ctx, who, "missing", HostUpdate{Name: "x", Origins: []string{"https://x.example"}, AuthorizeURL: "https://x.example/a", WebSocketURL: "wss://x.example/w"})
	mustFailWith(t, e, 404, "not_found", "")
	_, e = s.UpdateHost(ctx, who, "docs-site", HostUpdate{Name: "x", Origins: nil})
	mustFailWith(t, e, 422, "invalid_value", "required")

	// 키 더하기·빼기
	added, e := s.AddHostKey(ctx, who, "docs-site", KeyInput{KID: "pem-1", PublicKey: edPEM(t)})
	mustOK(t, e)
	if len(added.Keys) != 3 {
		t.Fatalf("keys after add = %d", len(added.Keys))
	}
	_, e = s.AddHostKey(ctx, who, "docs-site", KeyInput{KID: "ed-1", PublicKey: edJWK(t, nil)})
	mustFailWith(t, e, 409, "conflict", "kid_taken")
	_, e = s.AddHostKey(ctx, who, "docs-site", KeyInput{KID: "ed-copy", PublicKey: host.Keys[0].JWK})
	mustFailWith(t, e, 409, "conflict", "key_duplicate")
	_, e = s.AddHostKey(ctx, who, "missing", KeyInput{KID: "k", PublicKey: edJWK(t, nil)})
	mustFailWith(t, e, 404, "not_found", "")
	_, e = s.AddHostKey(ctx, who, "docs-site", KeyInput{KID: "bad", PublicKey: "nonsense"})
	mustFailWith(t, e, 422, "invalid_value", "key_format")
	removed, e := s.RemoveHostKey(ctx, who, "docs-site", "ed-1")
	mustOK(t, e)
	if len(removed.Keys) != 2 {
		t.Fatalf("keys after remove = %d", len(removed.Keys))
	}
	_, e = s.RemoveHostKey(ctx, who, "docs-site", "ed-1")
	mustFailWith(t, e, 404, "not_found", "")

	// 지우기: 키도 함께 사라진다.
	mustOK(t, s.DeleteHost(ctx, who, "docs-site"))
	mustFailWith(t, s.DeleteHost(ctx, who, "docs-site"), 404, "not_found", "")
	var n int
	if err := s.db.QueryRow("SELECT COUNT(*) FROM host_keys").Scan(&n); err != nil || n != 0 {
		t.Fatalf("host keys left after delete: %d, %v", n, err)
	}

	page, _ := s.ListAudit(ctx, AuditQuery{Category: "host.", Limit: 50})
	var actions []string
	for i := len(page.Entries) - 1; i >= 0; i-- {
		actions = append(actions, page.Entries[i].Action)
	}
	want := "host.create host.update host.key_add host.key_remove host.delete"
	if strings.Join(actions, " ") != want {
		t.Fatalf("audit actions = %v, want %s", actions, want)
	}
	// 키 본문(JWK)은 기록에 넣지 않고 지문만 넣는다.
	for _, entry := range page.Entries {
		for k, v := range entry.Detail {
			if strings.Contains(k+toString(v), `"kty"`) {
				t.Errorf("audit holds a key body: %v", entry.Detail)
			}
		}
	}
}

func TestCreateHostIsAtomicWhenAKeyIsInvalid(t *testing.T) {
	s, who := newHostFixture(t)
	ctx := context.Background()
	for name, keys := range map[string][]KeyInput{
		"bad key":       {{KID: "ok", PublicKey: edJWK(t, nil)}, {KID: "bad", PublicKey: `{"kty":"RSA"}`}},
		"duplicate kid": {{KID: "same", PublicKey: edJWK(t, nil)}, {KID: "same", PublicKey: edJWK(t, nil)}},
	} {
		_, e := s.CreateHost(ctx, who, HostInput{ID: "atomic", Name: "Atomic", Origins: []string{"https://a.example"}, AuthorizeURL: "https://a.example/a", WebSocketURL: "wss://a.example/w", Keys: keys})
		if e == nil {
			t.Fatalf("%s: expected an error", name)
		}
		if hosts, _ := s.ListHosts(ctx); len(hosts) != 0 {
			t.Fatalf("%s: a failed create left a host behind", name)
		}
	}
	// 같은 kid는 호스트마다 따로 쓸 수 있다.
	for _, id := range []string{"one", "two"} {
		_, e := s.CreateHost(ctx, who, HostInput{ID: id, Name: id, Origins: []string{"https://" + id + ".example"}, AuthorizeURL: "https://" + id + ".example/a", WebSocketURL: "wss://" + id + ".example/w", Keys: []KeyInput{{KID: "main", PublicKey: edJWK(t, nil)}}})
		mustOK(t, e)
	}
}

func TestCreateHostValidation(t *testing.T) {
	s, who := newHostFixture(t)
	ctx := context.Background()
	good := HostInput{ID: "ok", Name: "Ok", Origins: []string{"https://a.example"}, AuthorizeURL: "https://a.example/a", WebSocketURL: "wss://a.example/w"}
	for name, mutate := range map[string]func(*HostInput){
		"empty id":           func(in *HostInput) { in.ID = "" },
		"upper id":           func(in *HostInput) { in.ID = "Docs" },
		"empty name":         func(in *HostInput) { in.Name = "" },
		"no origin":          func(in *HostInput) { in.Origins = nil },
		"http origin":        func(in *HostInput) { in.Origins = []string{"http://a.example"} },
		"no authorize":       func(in *HostInput) { in.AuthorizeURL = "" },
		"no websocket":       func(in *HostInput) { in.WebSocketURL = "" },
		"foreign authorize":  func(in *HostInput) { in.AuthorizeURL = "https://other.example/a" },
		"foreign websocket":  func(in *HostInput) { in.WebSocketURL = "wss://other.example/w" },
		"plain websocket":    func(in *HostInput) { in.WebSocketURL = "ws://a.example/w" },
		"https websocket":    func(in *HostInput) { in.WebSocketURL = "https://a.example/w" },
		"authorize fragment": func(in *HostInput) { in.AuthorizeURL = "https://a.example/a#x" },
		"authorize login":    func(in *HostInput) { in.AuthorizeURL = "https://user:pw@a.example/a" },
		"wildcard origin":    func(in *HostInput) { in.Origins = []string{"https://*.a.example"} },
		"path origin":        func(in *HostInput) { in.Origins = []string{"https://a.example/app"} },
		"too many keys": func(in *HostInput) {
			for i := 0; i < maxKeysPerHost+1; i++ {
				in.Keys = append(in.Keys, KeyInput{KID: "k" + strings.Repeat("x", i+1), PublicKey: edJWK(t, nil)})
			}
		},
	} {
		in := good
		mutate(&in)
		if _, e := s.CreateHost(ctx, who, in); e == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if hosts, _ := s.ListHosts(ctx); len(hosts) != 0 {
		t.Fatal("invalid creates left hosts behind")
	}
	// enabled를 생략하면 사용 중으로 만든다.
	host, e := s.CreateHost(ctx, who, good)
	mustOK(t, e)
	if !host.Enabled {
		t.Fatal("a host created without 'enabled' is off")
	}
}
