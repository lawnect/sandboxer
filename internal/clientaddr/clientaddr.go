// Package clientaddr는 요청의 실제 접속 IP와 TLS 여부를 정한다.
//
// ## 목적
//   - 리버스 프록시 뒤에서는 TCP 상대가 프록시 주소다. 그대로 쓰면 관리 콘솔의 로그인 제한·감사 기록·접근 기록이 모두 한 IP로 묶인다.
//   - 프록시가 싣는 `X-Forwarded-For`·`X-Forwarded-Proto`(와 `Forwarded`)는 아무나 위조할 수 있다.
//     그래서 운영자가 믿는 프록시 목록(`--trusted-proxies`)에서 온 요청의 머리글만 읽는다.
//   - 실제 접속 IP를 쓰는 모든 곳(접근 기록, 세션·DNS 거절 기록, 관리 콘솔의 로그인 제한·감사)은 이 패키지의 [IP] 하나만 부른다.
//
// ## 파이프라인
//
//	리스너 → [Trust.Wrap] (요청마다 한 번 [Trust.Resolve]: 상대 주소가 믿는 프록시일 때만 머리글을 읽음)
//	  → 컨텍스트에 [Info] 저장 → 이후 코드는 [IP]·[Secure]·[Lookup]만 부름
//
// ## 불변식
//   - 상대(TCP) 주소가 믿는 프록시가 아니면 어떤 머리글도 읽지 않는다. 상대 주소가 곧 접속 IP다.
//   - `X-Forwarded-For`는 오른쪽(가장 가까운 프록시)부터 읽어, 믿는 프록시가 아닌 첫 주소를 접속 IP로 쓴다. 왼쪽 값은 클라이언트가 마음대로 쓸 수 있기 때문이다.
//     읽을 수 없는 값(빈 값·`unknown`·가린 식별자)을 만나면 거기서 멈추고 그 앞에서 본 가장 바깥쪽 프록시 주소를 쓴다.
//   - `X-Forwarded-For`·`X-Forwarded-Proto`가 있으면 그것만 읽고, 없을 때만 `Forwarded`를 읽는다. 프록시가 자기가 쓰지 않는 쪽 머리글을
//     지우지 않으면 클라이언트가 그쪽에 아무 값이나 실어 보낼 수 있는데(Caddy는 `Forwarded`를 그대로 넘긴다), 두 머리글을 섞어 읽으면 그 값이 판정에 끼기 때문이다.
//     프록시가 `Forwarded`만 쓰는 구성이면 들어오는 `X-Forwarded-*`를 지우게 한다(운영 안내의 점검표).
//   - https 여부도 믿는 프록시가 알린 것만 쓴다. `X-Forwarded-Proto`의 가장 오른쪽 값을 읽고, `X-Forwarded-For`·`X-Forwarded-Proto`가 둘 다 없을 때만
//     `Forwarded`의 가장 오른쪽 단계(가장 가까운 프록시가 쓴 것)의 `proto`를 읽는다. 왼쪽 단계는 클라이언트가 쓸 수 있다.
//   - 믿는 목록에는 프록시 주소만 넣는다. 사용자가 속한 망을 넣으면 사용자 주소도 "믿는 프록시"로 건너뛰어 그 왼쪽의 위조 값이 접속 IP가 된다.
//     그래서 호스트 비트가 남은 범위(`10.1.2.3/8`)는 뜻이 모호해 거절하고, 넓은 범위는 시작할 때 경고한다([Trust.Broad]).
//   - [Trust]가 nil이면 루프백만 믿는다(기본값). 직접 TLS를 끝내는 방식은 [None]을 써서 아무것도 믿지 않는다.
//   - [Resolve]를 거치지 않은 요청에서 [IP]는 TCP 상대 주소만 돌려준다. 머리글을 믿는 길은 [Trust] 하나뿐이다.
package clientaddr

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"strings"
)

// maxHops는 머리글에서 오른쪽부터 읽는 단계의 상한이다. 비정상적으로 긴 머리글에 시간을 쓰지 않으려는 것이다.
const maxHops = 32

type contextKey struct{}

// Info는 요청 하나를 해석한 결과다.
type Info struct {
	// IP는 실제 접속 IP다(정규화한 문자열). 믿는 프록시를 거치지 않았으면 Peer와 같다.
	IP string
	// Peer는 TCP 상대 주소다(프록시이거나 직접 접속자).
	Peer string
	// Proxied는 상대가 믿는 프록시 목록에 있어 머리글을 읽었다는 뜻이다.
	Proxied bool
	// Secure는 이 서버가 TLS로 받았거나 믿는 프록시가 https라고 알렸다는 뜻이다.
	Secure bool
}

// Trust는 머리글을 믿어 줄 프록시 주소 목록이다. nil은 루프백만 믿는 기본값이다.
type Trust struct {
	prefixes []netip.Prefix
}

var loopbackPrefixes = []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8"), netip.MustParsePrefix("::1/128")}

// Loopback은 루프백(127.0.0.0/8, ::1)만 믿는 기본 목록이다.
func Loopback() *Trust { return &Trust{prefixes: loopbackPrefixes} }

// None은 아무것도 믿지 않는 목록이다. 서버가 TLS를 직접 끝내서 모든 상대가 곧 사용자인 방식에서 쓴다.
func None() *Trust { return &Trust{prefixes: []netip.Prefix{}} }

// Parse는 쉼표나 공백으로 나눈 CIDR(또는 주소 하나) 목록을 읽는다. 하나라도 잘못되면 어떤 값이 왜 잘못인지 담은 오류를 돌려준다.
func Parse(list string) (*Trust, error) {
	fields := strings.FieldsFunc(list, func(r rune) bool { return r == ',' || r == ' ' || r == '\t' || r == '\n' })
	if len(fields) == 0 {
		return nil, errors.New("the trusted proxy list is empty; give your proxies' addresses or CIDR ranges, such as 10.0.0.5,192.168.1.5")
	}
	prefixes := make([]netip.Prefix, 0, len(fields))
	for _, field := range fields {
		var prefix netip.Prefix
		if strings.Contains(field, "/") {
			p, err := netip.ParsePrefix(field)
			if err != nil {
				return nil, fmt.Errorf("trusted proxy %q is not a valid CIDR range: %w", field, err)
			}
			if p.Addr().Zone() != "" {
				return nil, fmt.Errorf("trusted proxy %q must not carry an interface zone", field)
			}
			// 호스트 비트가 남은 범위는 "주소 하나"와 "그 망 전체" 가운데 무엇을 뜻하는지 모른다. 조용히 넓히면 사용자 망까지 믿게 될 수 있다.
			if p.Masked() != p {
				return nil, fmt.Errorf("trusted proxy %q has host bits set; write the single address %s or the whole range %s", field, p.Addr(), p.Masked())
			}
			if p.Addr().Is4In6() {
				if p.Bits() < 96 {
					return nil, fmt.Errorf("trusted proxy %q uses an IPv4-mapped IPv6 prefix shorter than /96; write it as an IPv4 CIDR", field)
				}
				p = netip.PrefixFrom(p.Addr().Unmap(), p.Bits()-96)
			}
			prefix = p
		} else {
			a, err := netip.ParseAddr(field)
			if err != nil {
				return nil, fmt.Errorf("trusted proxy %q is not an IP address or CIDR range: %w", field, err)
			}
			if a.Zone() != "" {
				return nil, fmt.Errorf("trusted proxy %q must not carry an interface zone", field)
			}
			a = a.Unmap()
			prefix = netip.PrefixFrom(a, a.BitLen())
		}
		prefixes = append(prefixes, prefix)
	}
	return &Trust{prefixes: prefixes}, nil
}

func (t *Trust) list() []netip.Prefix {
	if t == nil {
		return loopbackPrefixes
	}
	return t.prefixes
}

// String은 믿는 범위를 쉼표로 이은 글자다. 아무것도 믿지 않으면 "none"이다.
func (t *Trust) String() string {
	list := t.list()
	if len(list) == 0 {
		return "none"
	}
	parts := make([]string, len(list))
	for i, p := range list {
		parts[i] = p.String()
	}
	return strings.Join(parts, ",")
}

// IsLoopbackOnly는 믿는 범위가 루프백뿐인지(기본값인지) 알려 준다.
func (t *Trust) IsLoopbackOnly() bool {
	for _, p := range t.list() {
		if !p.Addr().IsLoopback() {
			return false
		}
	}
	return len(t.list()) > 0
}

// Broad는 목록이 넓은 범위(IPv4 주소 2^24개 이상, 즉 /8 넓이, 또는 /48보다 넓은 IPv6 범위)를 믿는지 알려 준다.
// 그 안에 사용자 기기가 있으면 사용자가 접속 IP를 위조할 수 있으므로 시작할 때 경고한다. 겹치는 범위는 겹친 만큼 더 세므로 판정은 넓게 잡히는 쪽이다.
func (t *Trust) Broad() bool {
	var v4 uint64
	for _, p := range t.list() {
		if p.Addr().Is4() {
			v4 += uint64(1) << (32 - p.Bits())
		} else if p.Bits() < 48 {
			return true
		}
	}
	return v4 >= uint64(1)<<24
}

// TrustsEverything은 목록이 모든 주소를 덮는지(0.0.0.0/0이나 ::/0) 알려 준다. 이 경우 포트에 닿는 누구나 접속 주소를 위조할 수 있다.
func (t *Trust) TrustsEverything() bool {
	for _, p := range t.list() {
		if p.Bits() == 0 {
			return true
		}
	}
	return false
}

func (t *Trust) trusts(a netip.Addr) bool {
	a = a.Unmap()
	for _, p := range t.list() {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

// Wrap은 요청마다 [Trust.Resolve]를 한 번 거치게 하는 핸들러다. 리스너마다 가장 바깥에 둔다.
func (t *Trust) Wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, t.Resolve(r))
	})
}

// Resolve는 요청을 해석해 결과를 컨텍스트에 붙인 요청을 돌려준다. 이미 해석한 요청은 그대로 돌려준다.
func (t *Trust) Resolve(r *http.Request) *http.Request {
	if _, ok := r.Context().Value(contextKey{}).(*Info); ok {
		return r
	}
	info := t.inspect(r)
	return r.WithContext(context.WithValue(r.Context(), contextKey{}, &info))
}

// Lookup은 [Trust.Resolve]가 붙인 결과를 돌려준다. 해석하지 않은 요청이면 false다.
func Lookup(r *http.Request) (Info, bool) {
	info, ok := r.Context().Value(contextKey{}).(*Info)
	if !ok {
		return Info{}, false
	}
	return *info, true
}

// IP는 실제 접속 IP를 돌려준다. 해석하지 않은 요청이면 TCP 상대 주소만 돌려준다(머리글을 믿지 않는다).
func IP(r *http.Request) string {
	if info, ok := Lookup(r); ok {
		return info.IP
	}
	return peerString(r.RemoteAddr)
}

// Secure는 요청이 TLS로 왔는지 돌려준다. 해석하지 않은 요청이면 이 서버가 직접 받은 TLS만 인정한다.
func Secure(r *http.Request) bool {
	if info, ok := Lookup(r); ok {
		return info.Secure
	}
	return r.TLS != nil
}

func peerString(remote string) string {
	if host, _, err := net.SplitHostPort(remote); err == nil {
		return host
	}
	return remote
}

func canonical(a netip.Addr) string { return a.Unmap().WithZone("").String() }

func (t *Trust) inspect(r *http.Request) Info {
	info := Info{Peer: peerString(r.RemoteAddr), Secure: r.TLS != nil}
	info.IP = info.Peer
	peer, err := netip.ParseAddr(info.Peer)
	if err != nil {
		return info // 유닉스 소켓 등 주소로 읽을 수 없는 상대는 머리글을 믿지 않는다.
	}
	info.Peer = canonical(peer)
	info.IP = info.Peer
	if !t.trusts(peer) {
		return info
	}
	info.Proxied = true

	rawXFF := r.Header.Values("X-Forwarded-For")
	rawXFP := r.Header.Values("X-Forwarded-Proto")
	xff := splitList(rawXFF)
	forwarded := parseForwarded(r.Header.Values("Forwarded"))
	forwardedFor := make([]string, len(forwarded))
	for i, element := range forwarded {
		if element.hasFor {
			forwardedFor[i] = element.forValue
		}
	}
	switch {
	case len(xff) > 0:
		info.IP = canonical(t.walk(peer, xff))
	case len(rawXFF) == 0 && len(rawXFP) == 0 && len(forwardedFor) > 0:
		info.IP = canonical(t.walk(peer, forwardedFor))
	}

	if !info.Secure {
		// 가장 오른쪽 값이 가장 가까운 프록시가 쓴 것이다. 위조할 수 있는 왼쪽 값은 읽지 않는다.
		proto := lastToken(rawXFP)
		// `Forwarded`는 X-Forwarded-*가 하나도 없을 때만, 그것도 가장 오른쪽 단계만 읽는다(왼쪽 단계와 섞어 읽으면 클라이언트 값이 낄 수 있다).
		if proto == "" && len(rawXFF) == 0 && len(rawXFP) == 0 && len(forwarded) > 0 {
			proto = forwarded[len(forwarded)-1].proto
		}
		info.Secure = strings.EqualFold(proto, "https")
	}
	return info
}

// walk는 peer에서 시작해 머리글의 주소를 오른쪽부터 읽으며, 믿는 프록시가 아닌 첫 주소를 돌려준다.
// 읽을 수 없는 값을 만나거나 단계 상한에 닿으면 거기까지 확인된 가장 바깥쪽 주소를 돌려준다. 모두 믿는 프록시면 가장 왼쪽 주소다.
func (t *Trust) walk(peer netip.Addr, tokens []string) netip.Addr {
	current := peer
	for i := len(tokens) - 1; i >= 0 && len(tokens)-1-i < maxHops; i-- {
		addr, ok := parseNode(tokens[i])
		if !ok {
			return current
		}
		if !t.trusts(addr) {
			return addr
		}
		current = addr
	}
	return current
}

// parseNode는 `1.2.3.4`, `1.2.3.4:5678`, `[2001:db8::1]:4711`, `2001:db8::1`, `"[2001:db8::1]"`을 주소로 읽는다.
func parseNode(s string) (netip.Addr, bool) {
	s = strings.Trim(strings.TrimSpace(s), `"`)
	if s == "" {
		return netip.Addr{}, false
	}
	if ap, err := netip.ParseAddrPort(s); err == nil {
		return ap.Addr().Unmap().WithZone(""), true
	}
	if strings.HasPrefix(s, "[") && strings.HasSuffix(s, "]") {
		s = s[1 : len(s)-1]
	}
	a, err := netip.ParseAddr(s)
	if err != nil {
		return netip.Addr{}, false
	}
	return a.Unmap().WithZone(""), true
}

// splitList는 머리글 값 여러 줄을 쉼표로 나눠 왼쪽부터의 조각 목록으로 만든다. 빈 줄·빈 조각도 남긴다(읽을 수 없는 값으로 취급하려는 것이다).
func splitList(values []string) []string {
	var out []string
	for _, v := range values {
		if strings.TrimSpace(v) == "" {
			out = append(out, "")
			continue
		}
		for _, part := range strings.Split(v, ",") {
			out = append(out, strings.TrimSpace(part))
		}
	}
	return out
}

// lastToken은 쉼표로 나뉜 머리글에서 가장 오른쪽(가장 가까운 프록시가 쓴) 값이다.
func lastToken(values []string) string {
	tokens := splitList(values)
	if len(tokens) == 0 {
		return ""
	}
	return strings.TrimSpace(tokens[len(tokens)-1])
}

type forwardedElement struct {
	hasFor   bool
	forValue string
	proto    string
}

// parseForwarded는 RFC 7239 `Forwarded` 머리글을 단계(쉼표) 순서대로 읽는다. 따옴표 안의 쉼표·세미콜론은 구분자가 아니다.
func parseForwarded(values []string) []forwardedElement {
	var out []forwardedElement
	for _, v := range values {
		for _, element := range splitOutsideQuotes(v, ',') {
			if strings.TrimSpace(element) == "" {
				continue
			}
			var parsed forwardedElement
			for _, pair := range splitOutsideQuotes(element, ';') {
				key, value, ok := strings.Cut(pair, "=")
				if !ok {
					continue
				}
				value = strings.TrimSpace(value)
				if len(value) >= 2 && value[0] == '"' && value[len(value)-1] == '"' {
					value = strings.ReplaceAll(value[1:len(value)-1], `\"`, `"`)
				}
				switch strings.ToLower(strings.TrimSpace(key)) {
				case "for":
					parsed.hasFor, parsed.forValue = true, value
				case "proto":
					parsed.proto = value
				}
			}
			out = append(out, parsed)
		}
	}
	return out
}

func splitOutsideQuotes(s string, sep byte) []string {
	var parts []string
	start, quoted := 0, false
	for i := 0; i < len(s); i++ {
		switch {
		case s[i] == '\\' && quoted:
			i++
		case s[i] == '"':
			quoted = !quoted
		case s[i] == sep && !quoted:
			parts = append(parts, s[start:i])
			start = i + 1
		}
	}
	return append(parts, s[start:])
}
