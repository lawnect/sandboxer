package proxy

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/lawnect/sandboxer/internal/egress"
)

// planRanges는 PLAN의 직접 연결 차단 목록을 시험 쪽에서 따로 적은 것이다(구현 표를 그대로 읽어 오지 않는다).
// 각 대역의 맨 앞·맨 뒤 주소가 모두 막혀야 한다.
var planRanges = []struct{ name, cidr string }{
	{"loopback", "127.0.0.0/8"},
	{"private 10/8", "10.0.0.0/8"},
	{"private 172.16/12", "172.16.0.0/12"},
	{"private 192.168/16", "192.168.0.0/16"},
	{"link-local (cloud metadata)", "169.254.0.0/16"},
	{"this network", "0.0.0.0/8"},
	{"shared address space", "100.64.0.0/10"},
	{"benchmarking", "198.18.0.0/15"},
	{"IETF protocol assignments", "192.0.0.0/24"},
	{"multicast", "224.0.0.0/4"},
	{"reserved and broadcast", "240.0.0.0/4"},
	{"Azure wire server", "168.63.129.16/32"},
	{"IPv6 loopback and unspecified", "::/96"},
	{"IPv6 unique local (ULA)", "fc00::/7"},
	{"IPv6 link-local", "fe80::/10"},
	{"IPv6 multicast", "ff00::/8"},
	{"NAT64 well-known", "64:ff9b::/96"},
	{"NAT64 local-use", "64:ff9b:1::/48"},
	{"IPv4-translated (SIIT)", "::ffff:0:0:0/96"},
	{"6to4", "2002::/16"},
	{"Teredo", "2001::/32"},
	{"discard-only", "100::/64"},
	{"IPv6 documentation", "2001:db8::/32"},
}

// publicAddresses는 막히면 안 되는 공개 주소다.
var publicAddresses = []string{"8.8.8.8", "1.1.1.1", "93.184.216.34", "203.0.113.5", "198.51.100.7", "2606:4700:4700::1111", "2a00:1450:4001:81d::200e"}

func lastAddr(p netip.Prefix) netip.Addr {
	b := p.Addr().AsSlice()
	for bit := p.Bits(); bit < len(b)*8; bit++ {
		b[bit/8] |= 0x80 >> (bit % 8)
	}
	a, _ := netip.AddrFromSlice(b)
	return a
}

func TestEveryPlannedRangeIsBlockedAtItsEdges(t *testing.T) {
	for _, r := range planRanges {
		t.Run(r.name, func(t *testing.T) {
			p := netip.MustParsePrefix(r.cidr)
			for _, ip := range []netip.Addr{p.Addr(), lastAddr(p)} {
				if reason := BlockedReason(ip, nil, egress.Default()); reason == "" {
					t.Errorf("%s (%s) is not blocked", ip, r.cidr)
				}
			}
		})
	}
	for _, s := range publicAddresses {
		if reason := BlockedReason(netip.MustParseAddr(s), nil, egress.Default()); reason != "" {
			t.Errorf("public address %s blocked: %s", s, reason)
		}
	}
}

// TestIPv4RangesStayBlockedInEmbeddedForms는 IPv4 차단 대역을 IPv4-mapped, NAT64, 6to4 등에 실어도 막힘을 본다.
func TestIPv4RangesStayBlockedInEmbeddedForms(t *testing.T) {
	for _, r := range planRanges {
		p := netip.MustParsePrefix(r.cidr)
		if !p.Addr().Is4() {
			continue
		}
		for _, v4 := range []netip.Addr{p.Addr(), lastAddr(p)} {
			b := v4.As4()
			forms := []string{
				"::ffff:" + v4.String(),
				fmt.Sprintf("64:ff9b::%x:%x", uint16(b[0])<<8|uint16(b[1]), uint16(b[2])<<8|uint16(b[3])),
				fmt.Sprintf("64:ff9b:1::%x:%x", uint16(b[0])<<8|uint16(b[1]), uint16(b[2])<<8|uint16(b[3])),
				fmt.Sprintf("2002:%x:%x::1", uint16(b[0])<<8|uint16(b[1]), uint16(b[2])<<8|uint16(b[3])),
				fmt.Sprintf("::ffff:0:%x:%x", uint16(b[0])<<8|uint16(b[1]), uint16(b[2])<<8|uint16(b[3])),
				fmt.Sprintf("::%x:%x", uint16(b[0])<<8|uint16(b[1]), uint16(b[2])<<8|uint16(b[3])),
			}
			for _, form := range forms {
				ip := netip.MustParseAddr(form)
				if BlockedReason(ip, nil, egress.Default()) == "" {
					t.Errorf("%s (carrying %s from %s) is not blocked", form, v4, r.name)
				}
			}
		}
	}
	// NAT64로 실은 공개 IPv4도 막는다. 번역기가 어디로 보낼지 서버가 알 수 없기 때문이다.
	for _, form := range []string{"64:ff9b::808:808", "::ffff:8.8.8.8", "2002:808:808::1"} {
		if BlockedReason(netip.MustParseAddr(form), nil, egress.Default()) == "" {
			t.Errorf("%s is accepted", form)
		}
	}
}

func TestBlockedReasonCoversOwnAddressesAndCustomerRanges(t *testing.T) {
	own := StaticOwn(netip.MustParseAddr("8.8.4.4"), netip.MustParseAddr("2606:4700:4700::1001"))
	pol := &egress.Policy{Deny: []netip.Prefix{netip.MustParsePrefix("203.0.113.0/24"), netip.MustParsePrefix("2001:4860::/32")}}
	for ip, want := range map[string]string{
		"8.8.4.4": "address of this server", "::ffff:8.8.4.4": "IPv4-mapped", "2606:4700:4700::1001": "address of this server",
		"203.0.113.9": "console", "2001:4860:4860::8888": "console", "8.8.8.8": "",
	} {
		reason := BlockedReason(netip.MustParseAddr(ip), own, pol)
		if (want == "") != (reason == "") || !strings.Contains(reason, want) {
			t.Errorf("%s: reason %q, want %q", ip, reason, want)
		}
	}
	if reason := BlockedReason(netip.MustParseAddr("fe80::1%eth0"), own, pol); reason == "" {
		t.Error("an address with a zone is accepted")
	}
}

func TestOwnAddrsRefreshAfterTheyChange(t *testing.T) {
	current := []net.Addr{&net.IPNet{IP: net.ParseIP("192.0.2.10"), Mask: net.CIDRMask(24, 32)}}
	clock := &fakeClock{now: time.Unix(1000, 0)}
	own := &OwnAddrs{read: func() ([]net.Addr, error) { return current, nil }, maxAge: 30 * time.Second, now: clock.Now}
	if err := own.refresh(); err != nil {
		t.Fatal(err)
	}
	if own.Contains(netip.MustParseAddr("198.51.100.4")) {
		t.Fatal("unexpected own address")
	}
	// 인터페이스 주소가 바뀌어도 읽은 지 오래되기 전에는 이전 값을 쓴다. 지난 뒤에는 새 주소를 막는다.
	current = []net.Addr{&net.IPNet{IP: net.ParseIP("198.51.100.4"), Mask: net.CIDRMask(24, 32)}}
	if own.Contains(netip.MustParseAddr("198.51.100.4")) {
		t.Fatal("addresses were re-read before the refresh interval")
	}
	clock.advance(31 * time.Second)
	if !own.Contains(netip.MustParseAddr("198.51.100.4")) {
		t.Fatal("a new interface address is not blocked after the refresh interval")
	}
	// 읽기가 실패해도 이전 주소 집합을 유지한다.
	failing := &OwnAddrs{read: func() ([]net.Addr, error) { return nil, errors.New("boom") }, maxAge: time.Second, now: clock.Now, set: map[netip.Addr]bool{netip.MustParseAddr("192.0.2.1"): true}}
	clock.advance(time.Minute)
	if !failing.Contains(netip.MustParseAddr("192.0.2.1")) {
		t.Fatal("a failed refresh dropped the known addresses")
	}
}

type fakeClock struct{ now time.Time }

func (c *fakeClock) Now() time.Time          { return c.now }
func (c *fakeClock) advance(d time.Duration) { c.now = c.now.Add(d) }

func TestDirectCheckBlocksInternalAddresses(t *testing.T) {
	c := &Connector{Own: StaticOwn(netip.MustParseAddr("8.8.4.4"))}
	for _, host := range []string{"127.0.0.1", "127.255.0.1", "10.0.0.1", "172.31.255.255", "192.168.1.1", "169.254.169.254", "100.100.100.200", "168.63.129.16", "0.99.0.3", "100.64.0.0", "100.127.255.255", "198.18.0.0", "198.19.255.255", "::1", "fc00::1", "fd00:ec2::254", "fe80::a%lo0", "::ffff:192.168.1.4", "::ffff:8.8.8.8", "64:ff9b::a00:1", "64:ff9b:1::1", "224.0.0.1", "ff00::1", "::", "0.0.0.0", "255.255.255.255", "8.8.4.4"} {
		t.Run(host, func(t *testing.T) {
			if _, err := c.Check(context.Background(), host, 443, egress.Default()); !errors.Is(err, ErrDenied) {
				t.Fatalf("accepted %s: %v", host, err)
			}
		})
	}
}

func TestDirectCheckResolvesOnceChecksEveryAnswerAndPins(t *testing.T) {
	cases := []struct {
		ips  []string
		want []string // 고정된 주소들, 빈 목록이면 거절
	}{
		{[]string{"1.1.1.1", "127.0.0.1"}, nil},
		{[]string{"::ffff:1.1.1.1", "1.1.1.1"}, nil},
		{[]string{"8.8.8.8", "2606:4700:4700::1111"}, []string{"8.8.8.8", "2606:4700:4700::1111"}},
		{[]string{"2606:4700:4700::1111"}, []string{"2606:4700:4700::1111"}},
	}
	for _, c := range cases {
		calls := 0
		conn := &Connector{Resolve: func(context.Context, string) ([]netip.Addr, error) {
			calls++
			var addrs []netip.Addr
			for _, s := range c.ips {
				addrs = append(addrs, netip.MustParseAddr(s))
			}
			return addrs, nil
		}}
		target, err := conn.Check(context.Background(), "example.test", 443, egress.Default())
		var got []string
		for _, ip := range target.Pinned {
			got = append(got, ip.String())
		}
		if strings.Join(got, ",") != strings.Join(c.want, ",") || calls != 1 || (err != nil) != (c.want == nil) {
			t.Fatalf("%v: pinned %v, %v, %d lookups", c.ips, got, err, calls)
		}
	}
}

func TestPortRules(t *testing.T) {
	ctx := context.Background()
	c := &Connector{}
	pol := &egress.Policy{Ports: []uint16{80, 8080, 25, 445}}
	for _, tc := range []struct {
		port uint16
		ok   bool
		note string
	}{
		{80, true, ""}, {8080, true, ""},
		{443, false, "not in the allowed list"},
		{25, false, "closed even when the saved list names it (mail relay)"},
		{445, false, "SMB closed even when listed"},
		{465, false, "mail submission"}, {587, false, "mail submission"}, {139, false, "NetBIOS"},
	} {
		_, err := c.Check(ctx, "8.8.8.8", tc.port, pol)
		if (err == nil) != tc.ok || (err != nil && !errors.Is(err, ErrDenied)) {
			t.Errorf("port %d: %v (want ok=%v, %s)", tc.port, err, tc.ok, tc.note)
		}
	}
	if _, err := c.Check(ctx, "8.8.8.8", 25, egress.Default()); !errors.Is(err, ErrDenied) || !strings.Contains(err.Error(), "mail relay") {
		t.Fatalf("port 25 denial should name the reason: %v", err)
	}
}

func TestDirectCheckFollowsPolicy(t *testing.T) {
	ctx := context.Background()
	c := &Connector{}
	pol := &egress.Policy{Ports: []uint16{80, 8080}, Deny: []netip.Prefix{netip.MustParsePrefix("203.0.113.0/24"), netip.MustParsePrefix("2001:db8::/32")}}
	for _, tc := range []struct {
		host string
		port uint16
		want string // 빈 문자열이면 거절
	}{
		{"198.51.100.7", 80, "198.51.100.7:80"},
		{"198.51.100.7", 8080, "198.51.100.7:8080"},
		{"198.51.100.7", 443, ""}, // 정책 목록에 없는 포트
		{"203.0.113.9", 80, ""},   // 콘솔이 더한 대역
		{"2001:db8::5", 80, ""},   // IPv6 대역
		{"2606:4700:4700::1111", 80, "[2606:4700:4700::1111]:80"},
	} {
		target, err := c.Check(ctx, tc.host, tc.port, pol)
		got := ""
		if err == nil {
			got = net.JoinHostPort(target.Pinned[0].String(), fmt.Sprint(target.Port))
		}
		if got != tc.want || (err != nil) != (tc.want == "") || (err != nil && !errors.Is(err, ErrDenied)) {
			t.Errorf("%s:%d => %q, %v; want %q", tc.host, tc.port, got, err, tc.want)
		}
	}
}

func TestDirectCheckDeniesResolvedNameInDeniedRange(t *testing.T) {
	c := &Connector{Resolve: func(context.Context, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("198.51.100.20"), netip.MustParseAddr("203.0.113.20")}, nil
	}}
	pol := egress.Default()
	if _, err := c.Check(context.Background(), "mixed.test", 443, pol); err != nil {
		t.Fatalf("both answers are public: %v", err)
	}
	pol.Deny = []netip.Prefix{netip.MustParsePrefix("203.0.113.0/24")}
	if _, err := c.Check(context.Background(), "mixed.test", 443, pol); !errors.Is(err, ErrDenied) {
		t.Fatalf("one answer in a denied range must reject the name: %v", err)
	}
}

// TestConnectDialsOnlyPinnedAddressesInOrder는 직접 연결이 검사를 마친 주소만 차례로 시도하고 이름을 다시 풀지 않음을 본다.
func TestConnectDialsOnlyPinnedAddressesInOrder(t *testing.T) {
	var dials []string
	resolves := 0
	c := &Connector{
		Resolve: func(context.Context, string) ([]netip.Addr, error) {
			resolves++
			return []netip.Addr{netip.MustParseAddr("2606:4700:4700::1111"), netip.MustParseAddr("93.184.216.34")}, nil
		},
		Dial: func(_ context.Context, _, address string) (net.Conn, error) {
			dials = append(dials, address)
			if strings.HasPrefix(address, "[") {
				return nil, errors.New("no IPv6 route")
			}
			a, b := net.Pipe()
			b.Close()
			return a, nil
		},
	}
	pol := egress.Default()
	target, err := c.Check(context.Background(), "dual.test", 443, pol)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := c.Connect(context.Background(), pol, target)
	if err != nil {
		t.Fatal(err)
	}
	conn.Close()
	if strings.Join(dials, ",") != "[2606:4700:4700::1111]:443,93.184.216.34:443" || resolves != 1 {
		t.Fatalf("dialed %v after %d lookups", dials, resolves)
	}
}

func TestUpstreamModeChecksNumericAddressesAndNamesWithoutResolving(t *testing.T) {
	resolved := false
	c := &Connector{
		Own: StaticOwn(netip.MustParseAddr("8.8.4.4")),
		Resolve: func(context.Context, string) ([]netip.Addr, error) {
			resolved = true
			return nil, errors.New("must not resolve")
		},
	}
	pol := &egress.Policy{Ports: []uint16{80, 443}, Upstream: &egress.Upstream{Address: "127.0.0.1:3128"}, Deny: []netip.Prefix{netip.MustParsePrefix("203.0.113.0/24")}}
	ctx := context.Background()
	for _, host := range []string{"127.0.0.1", "10.1.2.3", "169.254.169.254", "198.18.0.77", "::1", "64:ff9b::a00:1", "8.8.4.4", "203.0.113.9"} {
		if _, err := c.Check(ctx, host, 443, pol); !errors.Is(err, ErrDenied) {
			t.Errorf("numeric %s accepted: %v", host, err)
		}
	}
	for _, name := range []string{
		"localhost", "LOCALHOST.", "app.localhost", "printer.local", "db.internal", "metadata.google.internal", "intranet", "metadata",
		"wpad", "a.b.in-addr.arpa", "2130706433", "0x7f.1", "127.1", "017700000001", "1.2.3.4.5", "foo.0x7f", "-bad.example.com", "bad_label!.example.com",
		"exa mple.com", "xn--.", "",
	} {
		if _, err := c.Check(ctx, name, 443, pol); !errors.Is(err, ErrDenied) {
			t.Errorf("name %q accepted: %v", name, err)
		}
	}
	for _, name := range []string{"example.com", "Example.COM.", "sub.example.co.uk", "xn--bcher-kva.example", "my_host.example.org", "a.b"} {
		target, err := c.Check(ctx, name, 80, pol)
		if err != nil || target.Host != normalizeName(name) || len(target.Pinned) != 0 {
			t.Errorf("name %q: %+v, %v", name, target, err)
		}
	}
	if target, err := c.Check(ctx, "93.184.216.34", 80, pol); err != nil || target.Host != "93.184.216.34" {
		t.Errorf("public numeric address: %+v, %v", target, err)
	}
	if resolved {
		t.Fatal("the server resolved a name while an upstream proxy is set")
	}
	// 포트 규칙은 상위 프록시 모드에서도 그대로다.
	if _, err := c.Check(ctx, "example.com", 25, pol); !errors.Is(err, ErrDenied) {
		t.Error("port 25 accepted in upstream mode")
	}
}
