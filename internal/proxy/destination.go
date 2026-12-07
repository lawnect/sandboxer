package proxy

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"time"

	"github.com/lawnect/sandboxer/internal/egress"
	"github.com/miekg/dns"
)

// ErrDenied는 정책이 목적지를 막았다는 뜻이다. 자세한 이유는 [DeniedError]에 있다.
var ErrDenied = errors.New("destination denied")

// ErrNoAddress는 이름에 주소가 없다는 뜻이다.
var ErrNoAddress = errors.New("no addresses")

// DeniedError는 목적지를 막은 이유다. 이유는 서버 로그에만 쓰고 게스트에는 알리지 않는다.
type DeniedError struct{ Reason string }

func (e *DeniedError) Error() string        { return "destination denied: " + e.Reason }
func (e *DeniedError) Is(target error) bool { return target == ErrDenied }

func denied(format string, args ...any) error {
	return &DeniedError{Reason: fmt.Sprintf(format, args...)}
}

// Resolver는 이름의 A·AAAA 주소를 모두 돌려준다(시험에서 바꾼다).
type Resolver func(context.Context, string) ([]netip.Addr, error)

// SystemResolver는 /etc/resolv.conf의 DNS 서버들에 차례로 A와 AAAA를 묻는다.
// 주소 계열을 보존해야 IPv4-mapped AAAA 같은 위장 표기를 가려낼 수 있다.
func SystemResolver(ctx context.Context, host string) ([]netip.Addr, error) {
	config, err := dns.ClientConfigFromFile("/etc/resolv.conf")
	if err != nil {
		return nil, err
	}
	if len(config.Servers) == 0 {
		return nil, errors.New("no DNS resolver")
	}
	query := func(kind uint16) (*dns.Msg, error) {
		msg := new(dns.Msg)
		msg.SetQuestion(dns.Fqdn(host), kind)
		var lastErr error
		for _, srv := range config.Servers {
			server := net.JoinHostPort(srv, config.Port)
			client := dns.Client{Timeout: 4 * time.Second}
			reply, _, err := client.ExchangeContext(ctx, msg, server)
			if err == nil && reply != nil && reply.Truncated {
				client.Net = "tcp"
				reply, _, err = client.ExchangeContext(ctx, msg, server)
			}
			if err == nil && reply != nil {
				return reply, nil
			}
			lastErr = err
			if ctx.Err() != nil {
				break
			}
		}
		if lastErr == nil {
			lastErr = errors.New("DNS lookup failed")
		}
		return nil, lastErr
	}
	var addresses []netip.Addr
	for _, kind := range []uint16{dns.TypeA, dns.TypeAAAA} {
		reply, err := query(kind)
		if err != nil {
			return nil, err
		}
		if reply.Rcode == dns.RcodeNameError {
			return nil, ErrNoAddress
		}
		if reply.Rcode != dns.RcodeSuccess {
			return nil, fmt.Errorf("DNS response %d", reply.Rcode)
		}
		for _, rr := range reply.Answer {
			switch a := rr.(type) {
			case *dns.A:
				if ip, ok := netip.AddrFromSlice(a.A); ok && ip.Is4() {
					addresses = append(addresses, ip)
				}
			case *dns.AAAA:
				if ip, ok := netip.AddrFromSlice(a.AAAA); ok && ip.Is6() {
					addresses = append(addresses, ip)
				}
			}
		}
	}
	return addresses, nil
}

// Connector는 게스트가 요청한 목적지를 검사하고 연결한다.
//
// ## 목적
//   - 직접 연결: 이름은 한 번만 풀고 모든 답을 검사한 뒤 그 주소에 고정해 연결한다(DNS rebinding 방어).
//   - 상위 프록시: 서버가 외부 이름을 풀 수 없다고 보고, 이름은 모양과 이름 차단 규칙만 거쳐 상위 프록시에 이름 그대로 넘긴다.
//     숫자 주소는 두 모드 모두 같은 차단 규칙을 거친다.
//
// ## 불변식
//   - 포트는 정책의 허용 목록과 남용 포트 표를 모두 통과해야 한다.
//   - 직접 연결은 이름을 다시 풀지 않는다. [Target.Pinned]에 든 주소로만 연결한다.
//   - 정책은 호출할 때 넘겨받은 값이다. 호출 도중 콘솔 설정이 바뀌어도 이 한 번의 판단은 같은 정책으로 끝난다.
type Connector struct {
	Own     *OwnAddrs
	Resolve Resolver
	// Dial은 직접 연결과 상위 프록시까지의 연결을 만든다. 비우면 net.Dialer를 쓴다.
	Dial func(ctx context.Context, network, address string) (net.Conn, error)
}

// Target은 검사를 마친 목적지다.
type Target struct {
	// Host는 상위 프록시에 넘길 이름이나 숫자 주소다. 직접 연결에서는 로그용 원래 이름이다.
	Host string
	Port uint16
	// Pinned는 직접 연결에서 모든 검사를 통과해 고정한 주소다(이 순서로 시도한다). 상위 프록시 모드에서는 비어 있다.
	Pinned []netip.Addr
}

// Address는 host:port 문자열이다.
func (t Target) Address() string { return net.JoinHostPort(t.Host, strconv.Itoa(int(t.Port))) }

func (c *Connector) resolver() Resolver {
	if c.Resolve != nil {
		return c.Resolve
	}
	return SystemResolver
}

// CheckedAddresses는 host(숫자 주소 또는 이름)가 가리키는 모든 주소를 검사해 돌려준다.
// 하나라도 막힌 범위에 들면 [ErrDenied]다. 이름을 풀 때 한 번만 묻는다.
func (c *Connector) CheckedAddresses(ctx context.Context, host string, pol *egress.Policy) ([]netip.Addr, error) {
	if host == "" || len(host) > 253 {
		return nil, denied("host is empty or too long")
	}
	addrs := []netip.Addr{}
	if ip, err := netip.ParseAddr(host); err == nil {
		addrs = append(addrs, ip)
	} else {
		name := normalizeName(host)
		if _, ok := dns.IsDomainName(name); !ok {
			return nil, denied("not a valid host name")
		}
		if addrs, err = c.resolver()(ctx, name); err != nil {
			return nil, err
		}
	}
	if len(addrs) == 0 {
		return nil, ErrNoAddress
	}
	for _, ip := range addrs {
		if reason := BlockedReason(ip, c.Own, pol); reason != "" {
			return nil, denied("%s is in a blocked range: %s", ip, reason)
		}
	}
	return addrs, nil
}

// Check는 목적지(host:port)를 정책에 비춰 보고 연결할 Target을 만든다.
func (c *Connector) Check(ctx context.Context, host string, port uint16, pol *egress.Policy) (Target, error) {
	if !pol.AllowsPort(port) {
		if why, abuse := egress.AbusePorts[port]; abuse {
			return Target{}, denied("port %d is closed (%s)", port, why)
		}
		return Target{}, denied("port %d is not in the allowed list", port)
	}
	if pol.Upstream != nil {
		return c.checkForUpstream(host, port, pol)
	}
	addrs, err := c.CheckedAddresses(ctx, host, pol)
	if err != nil {
		return Target{}, err
	}
	return Target{Host: host, Port: port, Pinned: addrs}, nil
}

// checkForUpstream은 상위 프록시 모드의 검사다. 숫자 주소는 차단 규칙을, 이름은 이름 규칙을 거친다.
func (c *Connector) checkForUpstream(host string, port uint16, pol *egress.Policy) (Target, error) {
	if host == "" || len(host) > 253 {
		return Target{}, denied("host is empty or too long")
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		if reason := BlockedReason(ip, c.Own, pol); reason != "" {
			return Target{}, denied("%s is in a blocked range: %s", ip, reason)
		}
		return Target{Host: ip.String(), Port: port}, nil
	}
	name := normalizeName(host)
	if reason := NameDenial(name); reason != "" {
		return Target{}, denied("name %q refused: %s", name, reason)
	}
	return Target{Host: name, Port: port}, nil
}

// dial은 Dial 필드나 기본 net.Dialer로 연결한다.
func (c *Connector) dial(ctx context.Context, address string) (net.Conn, error) {
	if c.Dial != nil {
		return c.Dial(ctx, "tcp", address)
	}
	return (&net.Dialer{}).DialContext(ctx, "tcp", address)
}

// maxPinnedAttempts는 이름 하나가 돌려준 주소를 차례로 시도하는 최대 횟수다.
const maxPinnedAttempts = 4

// Connect는 Target에 연결한다. 직접 연결은 고정한 주소를 차례로 시도하고, 상위 프록시는 CONNECT나 HTTP 전달로 나간다.
func (c *Connector) Connect(ctx context.Context, pol *egress.Policy, t Target) (net.Conn, error) {
	if pol.Upstream != nil {
		if t.Port == 80 {
			return c.forwardHTTP(ctx, pol.Upstream, t)
		}
		return egress.DialUpstreamWith(ctx, c.dialFunc(), pol.Upstream, t.Address())
	}
	var last error
	for i, ip := range t.Pinned {
		if i == maxPinnedAttempts {
			break
		}
		conn, err := c.dial(ctx, net.JoinHostPort(ip.String(), strconv.Itoa(int(t.Port))))
		if err == nil {
			return conn, nil
		}
		last = err
		if ctx.Err() != nil {
			break
		}
	}
	if last == nil {
		last = ErrNoAddress
	}
	return nil, last
}

func (c *Connector) dialFunc() func(context.Context, string, string) (net.Conn, error) {
	if c.Dial != nil {
		return c.Dial
	}
	return (&net.Dialer{}).DialContext
}
