package egress

import (
	"net/netip"
	"testing"
	"time"
)

func TestHolderSetReplacesPolicyWithoutAliasing(t *testing.T) {
	p := &Policy{Ports: []uint16{80}, Deny: []netip.Prefix{netip.MustParsePrefix("203.0.113.0/24")}, MaxStreams: 3, NewPerSecond: 4}
	h := NewHolder(p)
	p.Ports[0] = 22 // 넘긴 뒤 원본을 바꿔도 적용 중인 정책은 그대로여야 한다.
	got := h.Policy()
	if !got.AllowsPort(80) || got.AllowsPort(22) {
		t.Fatalf("holder aliases caller slice: %v", got.Ports)
	}
	h.Set(&Policy{Ports: []uint16{8080}, MaxStreams: 1, NewPerSecond: 1})
	if next := h.Policy(); next.AllowsPort(80) || !next.AllowsPort(8080) || next.MaxStreams != 1 {
		t.Fatalf("policy not replaced: %+v", next)
	}
	if got.MaxStreams != 3 {
		t.Fatal("an already-loaded policy changed after Set")
	}
}

func TestPolicyDeniesMappedAddresses(t *testing.T) {
	p := &Policy{Deny: []netip.Prefix{netip.MustParsePrefix("203.0.113.0/24"), netip.MustParsePrefix("2001:db8::/32")}}
	for ip, want := range map[string]bool{
		"203.0.113.9": true, "::ffff:203.0.113.9": true, "203.0.114.1": false, "2001:db8::1": true, "2001:db9::1": false,
	} {
		if got := p.Denies(netip.MustParseAddr(ip)); got != want {
			t.Errorf("Denies(%s) = %v, want %v", ip, got, want)
		}
	}
}

func TestSessionCountIsIdempotent(t *testing.T) {
	h := NewHolder(nil)
	a, b := h.OpenSession(), h.OpenSession()
	if h.Sessions() != 2 {
		t.Fatalf("sessions = %d", h.Sessions())
	}
	a()
	a()
	if h.Sessions() != 1 {
		t.Fatalf("double close counted twice: %d", h.Sessions())
	}
	b()
	if h.Sessions() != 0 {
		t.Fatalf("sessions = %d", h.Sessions())
	}
}

func TestBucketBurstThenSustainedRate(t *testing.T) {
	var b Bucket
	now := time.Unix(1000, 0)
	for i := 0; i < 5; i++ {
		if !b.Allow(now, 5) {
			t.Fatalf("burst call %d refused", i)
		}
	}
	if b.Allow(now, 5) {
		t.Fatal("sixth call in the same instant accepted")
	}
	if !b.Allow(now.Add(200*time.Millisecond), 5) {
		t.Fatal("one token should have refilled after 200ms at 5/s")
	}
	if b.Allow(now.Add(200*time.Millisecond), 5) {
		t.Fatal("only one token refilled")
	}
	// 속도를 낮추면 다음 호출부터 새 값이 적용된다.
	if b.Allow(now.Add(10*time.Second), 0) != true {
		t.Fatal("zero means unlimited")
	}
	b2 := Bucket{}
	if !b2.Allow(now, 1) || b2.Allow(now, 1) {
		t.Fatal("rate 1 should allow exactly one in an instant")
	}
}
