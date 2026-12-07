package admin

import (
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/lawnect/sandboxer/internal/egress"
)

var (
	hostIDPattern = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)
	hostnameLabel = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)
)

const (
	maxOrigins      = 20
	maxDeniedRanges = 200
	maxPorts        = 64
)

// checkHostID는 호스트 ID(주소의 #host= 값으로 쓰인다)의 형식을 본다.
func checkHostID(field, id string) *Error {
	switch {
	case id == "":
		return invalid(field, "required", "a host ID is required")
	case !hostIDPattern.MatchString(id):
		return invalid(field, "bad_format", "the host ID may use lowercase letters, digits and hyphens (1 to 63 characters, not starting or ending with a hyphen)")
	}
	return nil
}

// checkDisplayName은 호스트처럼 사람이 읽는 이름의 규칙이다: 1~100자, 앞뒤 공백·제어 문자 없음.
func checkDisplayName(field, name string) *Error {
	switch n := utf8.RuneCountInString(name); {
	case n == 0:
		return invalid(field, "required", "a name is required")
	case n > 100:
		return invalid(field, "too_long", "the name is longer than 100 characters")
	case strings.TrimSpace(name) != name:
		return invalid(field, "bad_format", "the name must not start or end with spaces")
	}
	for _, r := range name {
		if unicode.IsControl(r) {
			return invalid(field, "bad_format", "the name must not contain control characters")
		}
	}
	return nil
}

// loopbackName은 같은 컴퓨터 안에서만 닿는 이름이다. 개발할 때 호스트를 https 없이 띄울 수 있게 이 이름에만 http를 허용한다.
func loopbackName(host string) bool {
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return true
	}
	addr, err := netip.ParseAddr(host)
	return err == nil && addr.IsLoopback()
}

// normalizeOrigin은 정확한 https 출처 하나를 정규화한다. 경로·쿼리·계정 정보·와일드카드·기본 포트 표기는 허용하지 않거나 걷어 낸다.
// 개발용으로 루프백 주소(localhost, 127.0.0.1, ::1)에 한해 http도 받는다.
func normalizeOrigin(field, raw string) (string, *Error) {
	text := strings.TrimSpace(raw)
	if text == "" {
		return "", invalid(field, "required", "an origin is required")
	}
	if len(text) > 300 {
		return "", invalid(field, "too_long", "the origin is too long")
	}
	u, err := url.Parse(text)
	if err != nil || u.Host == "" {
		return "", invalid(field, "origin_format", "the origin must look like https://example.com")
	}
	if u.Scheme != "https" && !(u.Scheme == "http" && loopbackName(strings.ToLower(u.Hostname()))) {
		return "", invalid(field, "origin_scheme", "the origin must start with https://")
	}
	if u.User != nil || u.Path != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.Opaque != "" {
		return "", invalid(field, "origin_path", "the origin must not contain a path, query, fragment or credentials")
	}
	host := strings.ToLower(u.Hostname())
	if strings.Contains(host, "*") {
		return "", invalid(field, "origin_wildcard", "wildcards are not allowed; list each origin")
	}
	if e := checkHostname(field, host); e != nil {
		return "", e
	}
	port := u.Port()
	if port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 {
			return "", invalid(field, "origin_port", "the port must be between 1 and 65535")
		}
		if (n == 443 && u.Scheme == "https") || (n == 80 && u.Scheme == "http") {
			port = ""
		}
	}
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	if port != "" {
		host += ":" + port
	}
	return u.Scheme + "://" + host, nil
}

// checkHostname은 ASCII 호스트 이름이거나 IP 주소인지 본다(국제화 이름은 punycode로 적어야 한다).
func checkHostname(field, host string) *Error {
	if host == "" || len(host) > 253 {
		return invalid(field, "origin_host", "the host name is empty or too long")
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		if addr.Zone() != "" {
			return invalid(field, "origin_host", "zone identifiers are not allowed")
		}
		return nil
	}
	for _, label := range strings.Split(host, ".") {
		if !hostnameLabel.MatchString(label) {
			return invalid(field, "origin_host", "the host name may use letters, digits and hyphens (write international names in punycode)")
		}
	}
	return nil
}

// normalizeOrigins는 출처 목록을 정규화하고 중복을 거절한다. 하나 이상 있어야 한다.
func normalizeOrigins(field string, raw []string) ([]string, *Error) {
	if len(raw) == 0 {
		return nil, invalid(field, "required", "at least one allowed origin is required")
	}
	if len(raw) > maxOrigins {
		return nil, invalid(field, "too_many", fmt.Sprintf("at most %d origins are allowed", maxOrigins))
	}
	out := make([]string, 0, len(raw))
	for i, item := range raw {
		origin, e := normalizeOrigin(fmt.Sprintf("%s[%d]", field, i), item)
		if e != nil {
			return nil, e
		}
		if slices.Contains(out, origin) {
			return nil, invalid(fmt.Sprintf("%s[%d]", field, i), "duplicate", "this origin is listed twice")
		}
		out = append(out, origin)
	}
	return out, nil
}

// normalizeCIDR은 CIDR 또는 단일 IP를 정규화한다. 주소 비트는 마스크로 정리하고, IPv4-mapped 형은 IPv4로 바꾼다.
func normalizeCIDR(field, raw string) (netip.Prefix, *Error) {
	text := strings.TrimSpace(raw)
	if text == "" {
		return netip.Prefix{}, invalid(field, "required", "a range is required")
	}
	var prefix netip.Prefix
	if strings.Contains(text, "/") {
		p, err := netip.ParsePrefix(text)
		if err != nil {
			return netip.Prefix{}, invalid(field, "cidr_invalid", "write the range as an address and prefix length, for example 203.0.113.0/24")
		}
		prefix = p
	} else {
		a, err := netip.ParseAddr(text)
		if err != nil {
			return netip.Prefix{}, invalid(field, "cidr_invalid", "write the range as an address and prefix length, for example 203.0.113.0/24")
		}
		if a.Zone() != "" {
			// PrefixFrom은 존을 조용히 버리므로 만들기 전에 거절한다.
			return netip.Prefix{}, invalid(field, "cidr_invalid", "zone identifiers are not allowed")
		}
		prefix = netip.PrefixFrom(a, a.BitLen())
	}
	if prefix.Addr().Is4In6() && prefix.Bits() >= 96 {
		prefix = netip.PrefixFrom(prefix.Addr().Unmap(), prefix.Bits()-96)
	}
	if prefix.Bits() == 0 {
		return netip.Prefix{}, invalid(field, "cidr_too_broad", "a range covering every address is not allowed")
	}
	return prefix.Masked(), nil
}

func normalizeCIDRs(field string, raw []string) ([]netip.Prefix, *Error) {
	if len(raw) > maxDeniedRanges {
		return nil, invalid(field, "too_many", fmt.Sprintf("at most %d ranges are allowed", maxDeniedRanges))
	}
	out := make([]netip.Prefix, 0, len(raw))
	for i, item := range raw {
		prefix, e := normalizeCIDR(fmt.Sprintf("%s[%d]", field, i), item)
		if e != nil {
			return nil, e
		}
		if slices.Contains(out, prefix) {
			return nil, invalid(fmt.Sprintf("%s[%d]", field, i), "duplicate", "this range is listed twice")
		}
		out = append(out, prefix)
	}
	return out, nil
}

// blockedPort는 남용에 쓰이는 포트라서 허용 목록에 넣을 수 없다(메일 전송, 파일 공유 등). 목록은 프록시와 같은 egress.AbusePorts다.
func blockedPort(port int) string { return egress.AbusePorts[uint16(port)] }

// normalizePorts는 허용 포트 목록을 검증하고 정렬한다. 비어 있으면 아무 연결도 열 수 없으므로 거절한다.
func normalizePorts(field string, raw []int) ([]uint16, *Error) {
	if len(raw) == 0 {
		return nil, invalid(field, "required", "allow at least one port")
	}
	if len(raw) > maxPorts {
		return nil, invalid(field, "too_many", fmt.Sprintf("at most %d ports are allowed", maxPorts))
	}
	out := make([]uint16, 0, len(raw))
	for i, port := range raw {
		at := fmt.Sprintf("%s[%d]", field, i)
		switch {
		case port < 1 || port > 65535:
			return nil, invalid(at, "port_invalid", "a port is a number from 1 to 65535")
		case blockedPort(port) != "":
			return nil, invalid(at, "port_blocked", fmt.Sprintf("port %d (%s) cannot be allowed", port, blockedPort(port)))
		case slices.Contains(out, uint16(port)):
			return nil, invalid(at, "duplicate", "this port is listed twice")
		}
		out = append(out, uint16(port))
	}
	slices.Sort(out)
	return out, nil
}

// normalizeProxyURL은 http://host:port 꼴의 상위 프록시 주소를 확인하고 host:port를 돌려준다.
func normalizeProxyURL(field, raw string) (normalized, address string, e *Error) {
	text := strings.TrimSpace(raw)
	if text == "" {
		return "", "", invalid(field, "required", "the proxy address is required")
	}
	u, err := url.Parse(text)
	if err != nil || u.Host == "" {
		return "", "", invalid(field, "proxy_url_invalid", "write the proxy as http://host:port")
	}
	if u.Scheme != "http" {
		return "", "", invalid(field, "proxy_url_scheme", "the proxy address must start with http://")
	}
	if u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return "", "", invalid(field, "proxy_url_invalid", "write the proxy as http://host:port, without a path or credentials")
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil || port < 1 || port > 65535 {
		return "", "", invalid(field, "proxy_url_port", "include the proxy port, for example http://proxy.example:3128")
	}
	host := strings.ToLower(u.Hostname())
	if e := checkHostname(field, host); e != nil {
		return "", "", invalid(field, "proxy_url_invalid", "the proxy host name is not valid")
	}
	address = net.JoinHostPort(host, strconv.Itoa(port))
	return "http://" + address, address, nil
}

// checkProxyCredential은 상위 프록시 사용자 이름과 암호의 규칙이다. 기본 인증은 "이름:암호"라서 이름에 ':'를 쓸 수 없다.
func checkProxyCredential(field, value string, allowColon bool, max int) *Error {
	if len(value) > max {
		return invalid(field, "too_long", "the value is too long")
	}
	if !allowColon && strings.Contains(value, ":") {
		return invalid(field, "bad_format", "the user name must not contain a colon")
	}
	for _, r := range value {
		if unicode.IsControl(r) {
			return invalid(field, "bad_format", "control characters are not allowed")
		}
	}
	return nil
}
