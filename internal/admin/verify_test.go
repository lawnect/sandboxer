package admin

import (
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"errors"
	"sync/atomic"
	"testing"
)

func TestVerificationKeyReadsStoredKeysOffline(t *testing.T) {
	s, who := newHostFixture(t)
	ctx := context.Background()
	enabled := true
	_, e := s.CreateHost(ctx, who, HostInput{
		ID: "docs-site", Name: "Docs site", Enabled: &enabled, Origins: []string{"https://docs.example.com"},
		AuthorizeURL: "https://docs.example.com/a", WebSocketURL: "wss://docs.example.com/w",
		Keys: []KeyInput{{KID: "ed-1", PublicKey: edJWK(t, nil)}, {KID: "es-1", PublicKey: esJWK(t, nil)}, {KID: "pem-1", PublicKey: edPEM(t)}},
	})
	mustOK(t, e)

	ed, err := s.VerificationKey(ctx, "docs-site", "ed-1")
	if err != nil || ed.Algorithm != AlgEdDSA {
		t.Fatalf("ed-1: %+v, %v", ed, err)
	}
	if pub, ok := ed.Public.(ed25519.PublicKey); !ok || len(pub) != ed25519.PublicKeySize {
		t.Fatalf("ed-1 public key is %T", ed.Public)
	}
	es, err := s.VerificationKey(ctx, "docs-site", "es-1")
	if err != nil || es.Algorithm != AlgES256 {
		t.Fatalf("es-1: %+v, %v", es, err)
	}
	if pub, ok := es.Public.(*ecdsa.PublicKey); !ok || pub.Curve.Params().Name != "P-256" {
		t.Fatalf("es-1 public key is %T", es.Public)
	}
	if pem, err := s.VerificationKey(ctx, "docs-site", "pem-1"); err != nil || pem.Algorithm != AlgEdDSA {
		t.Fatalf("pem-1 (a PEM registered key must read back too): %+v, %v", pem, err)
	}

	if _, err := s.VerificationKey(ctx, "docs-site", "missing"); !errors.Is(err, ErrNoSuchKey) {
		t.Fatalf("unknown kid: %v", err)
	}
	if _, err := s.VerificationKey(ctx, "other-site", "ed-1"); !errors.Is(err, ErrNoSuchHost) {
		t.Fatalf("unknown host: %v", err)
	}
	// 키 id는 호스트마다 따로다.
	_, e = s.CreateHost(ctx, who, HostInput{ID: "other-site", Name: "Other", Enabled: &enabled, Origins: []string{"https://o.example.com"}, AuthorizeURL: "https://o.example.com/a", WebSocketURL: "wss://o.example.com/w", Keys: []KeyInput{{KID: "o-1", PublicKey: edJWK(t, nil)}}})
	mustOK(t, e)
	if _, err := s.VerificationKey(ctx, "other-site", "ed-1"); !errors.Is(err, ErrNoSuchKey) {
		t.Fatalf("another host's kid: %v", err)
	}

	_, e = s.UpdateHost(ctx, who, "docs-site", HostUpdate{Name: "Docs site", Origins: []string{"https://docs.example.com"}, AuthorizeURL: "https://docs.example.com/a", WebSocketURL: "wss://docs.example.com/w", Enabled: false})
	mustOK(t, e)
	if _, err := s.VerificationKey(ctx, "docs-site", "ed-1"); !errors.Is(err, ErrHostDisabled) {
		t.Fatalf("disabled host: %v", err)
	}
}

func TestHostsChangedHookRunsAfterCommittedChangesOnly(t *testing.T) {
	s, who := newHostFixture(t)
	ctx := context.Background()
	var calls atomic.Int32
	s.OnHostsChanged(func() { calls.Add(1) })
	enabled := true
	origins := []string{"https://docs.example.com"}

	_, e := s.CreateHost(ctx, who, HostInput{ID: "docs-site", Name: "Docs", Enabled: &enabled, Origins: origins, AuthorizeURL: "https://docs.example.com/a", WebSocketURL: "wss://docs.example.com/w", Keys: []KeyInput{{KID: "a", PublicKey: edJWK(t, nil)}, {KID: "b", PublicKey: edJWK(t, nil)}}})
	mustOK(t, e)
	if calls.Load() != 0 {
		t.Fatalf("creating a host cannot revoke anything, but the hook ran %d times", calls.Load())
	}
	// 바뀐 것이 없는 고치기는 알리지 않는다.
	_, e = s.UpdateHost(ctx, who, "docs-site", HostUpdate{Name: "Docs", Origins: origins, AuthorizeURL: "https://docs.example.com/a", WebSocketURL: "wss://docs.example.com/w", Enabled: true})
	mustOK(t, e)
	if calls.Load() != 0 {
		t.Fatalf("a no-op update ran the hook %d times", calls.Load())
	}
	_, e = s.UpdateHost(ctx, who, "docs-site", HostUpdate{Name: "Docs", Origins: origins, AuthorizeURL: "https://docs.example.com/a", WebSocketURL: "wss://docs.example.com/w", Enabled: false})
	mustOK(t, e)
	if calls.Load() != 1 {
		t.Fatalf("after disabling: %d calls", calls.Load())
	}
	_, e = s.RemoveHostKey(ctx, who, "docs-site", "a")
	mustOK(t, e)
	if calls.Load() != 2 {
		t.Fatalf("after removing a key: %d calls", calls.Load())
	}
	// 실패한 변경은 알리지 않는다.
	_, e = s.RemoveHostKey(ctx, who, "docs-site", "ghost")
	if e == nil {
		t.Fatal("removing a missing key succeeded")
	}
	mustOK(t, s.DeleteHost(ctx, who, "docs-site"))
	if calls.Load() != 3 {
		t.Fatalf("after deleting the host: %d calls", calls.Load())
	}
}
