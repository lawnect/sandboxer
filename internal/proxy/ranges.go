package proxy

import (
	"net"
	"net/netip"
	"sync"
	"time"

	"github.com/lawnect/sandboxer/internal/egress"
)

// blockedRange는 게스트가 닿으면 안 되는 대역 하나와 로그에 남길 이름이다.
type blockedRange struct {
	prefix netip.Prefix
	reason string
}

// blockedRanges는 PLAN의 직접 연결 차단 목록이다. 관리 콘솔로는 줄이거나 끌 수 없다.
// IPv4-mapped(::ffff:0:0/96) 주소는 대역 이전에 통째로 막으므로 표에 없다.
var blockedRanges = parseRanges([][2]string{
	// IPv4
	{"0.0.0.0/8", "this network"},
	{"10.0.0.0/8", "private network"},
	{"100.64.0.0/10", "shared address space (carrier-grade NAT, some cloud metadata)"},
	{"127.0.0.0/8", "loopback"},
	{"169.254.0.0/16", "link-local (cloud metadata)"},
	{"172.16.0.0/12", "private network"},
	{"192.0.0.0/24", "IETF protocol assignments"},
	{"192.88.99.0/24", "6to4 relay anycast"},
	{"192.168.0.0/16", "private network"},
	{"198.18.0.0/15", "benchmarking and guest virtual addresses"},
	{"224.0.0.0/4", "multicast"},
	{"240.0.0.0/4", "reserved and broadcast"},
	{"168.63.129.16/32", "cloud metadata (Azure wire server)"},
	// IPv6
	{"::/96", "unspecified, loopback and IPv4-compatible"},
	{"::ffff:0:0:0/96", "IPv4-translated (SIIT)"},
	{"64:ff9b::/96", "NAT64 (embeds an IPv4 address)"},
	{"64:ff9b:1::/48", "local-use NAT64 (embeds an IPv4 address)"},
	{"100::/64", "discard-only"},
	{"2001::/32", "Teredo (embeds an IPv4 address)"},
	{"2001:2::/48", "benchmarking"},
	{"2001:10::/28", "ORCHID"},
	{"2001:20::/28", "ORCHIDv2"},
	{"2001:db8::/32", "documentation"},
	{"2002::/16", "6to4 (embeds an IPv4 address)"},
	{"3fff::/20", "documentation"},
	{"fc00::/7", "unique local (cloud metadata fd00:ec2::254)"},
	{"fe80::/10", "link-local"},
	{"fec0::/10", "site-local"},
	{"ff00::/8", "multicast"},
})

func parseRanges(entries [][2]string) []blockedRange {
	out := make([]blockedRange, len(entries))
	for i, e := range entries {
		out[i] = blockedRange{prefix: netip.MustParsePrefix(e[0]), reason: e[1]}
	}
	return out
}

// OwnAddrs는 서버 자신의 네트워크 인터페이스 주소 집합이다. 게스트가 서버의 다른 포트나 서비스에 닿지 못하게 한다.
// 주소는 바뀔 수 있어(DHCP, 컨테이너 재연결) 일정 시간이 지나면 다시 읽는다.
type OwnAddrs struct {
	read   func() ([]net.Addr, error)
	maxAge time.Duration
	now    func() time.Time

	mu     sync.Mutex
	set    map[netip.Addr]bool
	loaded time.Time
}

// NewOwnAddrs는 인터페이스 주소를 읽는 OwnAddrs를 만든다. 처음 읽기가 실패하면 오류를 돌려준다.
func NewOwnAddrs() (*OwnAddrs, error) {
	o := &OwnAddrs{read: net.InterfaceAddrs, maxAge: 30 * time.Second, now: time.Now}
	if err := o.refresh(); err != nil {
		return nil, err
	}
	return o, nil
}

// StaticOwn은 고정된 주소 집합을 가진 OwnAddrs다. 개발 서버와 시험이 쓴다.
func StaticOwn(addrs ...netip.Addr) *OwnAddrs {
	set := map[netip.Addr]bool{}
	for _, a := range addrs {
		set[a.Unmap()] = true
	}
	return &OwnAddrs{set: set}
}

func (o *OwnAddrs) refresh() error {
	addrs, err := o.read()
	if err != nil {
		return err
	}
	set := make(map[netip.Addr]bool, len(addrs))
	for _, addr := range addrs {
		// 주소 문자열을 읽지 못하는 항목은 건너뛴다. 하나가 이상해도 나머지 주소는 막아야 한다.
		if p, err := netip.ParsePrefix(addr.String()); err == nil {
			set[p.Addr().Unmap()] = true
		}
	}
	o.set, o.loaded = set, o.now()
	return nil
}

// Contains는 ip가 서버 자신의 주소인지 본다. 읽은 지 오래됐으면 먼저 다시 읽고, 읽기가 실패하면 이전 값을 쓴다.
func (o *OwnAddrs) Contains(ip netip.Addr) bool {
	if o == nil {
		return false
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.read != nil && o.now().Sub(o.loaded) > o.maxAge {
		_ = o.refresh()
	}
	return o.set[ip.Unmap()]
}

// BlockedReason은 ip가 막힌 이유를 돌려주고, 막히지 않았으면 빈 문자열이다.
// 검사 순서는 표의 순서가 아니라 "모든 규칙을 통과해야 허용"이다.
//   - 영역 이름이 붙은 IPv6, 그 밖의 비공개용 주소는 거절한다.
//   - IPv4-mapped는 안에 든 IPv4가 공개 주소여도 거절한다(IPv4 정책을 우회하는 표기이기 때문이다).
//   - 서버 자신의 주소와 콘솔이 더한 대역도 거절한다.
func BlockedReason(ip netip.Addr, own *OwnAddrs, pol *egress.Policy) string {
	switch {
	case !ip.IsValid():
		return "invalid address"
	case ip.Zone() != "":
		return "address with a zone"
	case ip.Is4In6():
		return "IPv4-mapped IPv6 (could hide an IPv4 policy bypass)"
	case ip.IsUnspecified():
		return "unspecified address"
	}
	for _, r := range blockedRanges {
		if r.prefix.Contains(ip) {
			return r.reason
		}
	}
	// 위 표가 놓친 비공개 영역도 표준 라이브러리의 판정으로 한 번 더 막는다.
	if !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsMulticast() {
		return "not a public unicast address"
	}
	if own.Contains(ip) {
		return "address of this server"
	}
	if pol != nil && pol.Denies(ip) {
		return "range blocked in the admin console"
	}
	return ""
}
