package clientaddr

import (
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func request(remote string, header http.Header) *http.Request {
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.RemoteAddr = remote
	for k, v := range header {
		r.Header[http.CanonicalHeaderKey(k)] = v
	}
	return r
}

func TestParseTrustedProxies(t *testing.T) {
	good := map[string]string{
		"10.0.0.0/8":                   "10.0.0.0/8",
		"192.168.1.5":                  "192.168.1.5/32",
		"127.0.0.1, ::1 ,fd00::/8":     "127.0.0.1/32,::1/128,fd00::/8",
		"::ffff:10.0.0.7":              "10.0.0.7/32", // IPv4-mapped는 IPv4로 본다
		"172.29.84.2,\n172.29.85.0/24": "172.29.84.2/32,172.29.85.0/24",
	}
	for in, want := range good {
		trust, err := Parse(in)
		if err != nil {
			t.Fatalf("Parse(%q): %v", in, err)
		}
		if trust.String() != want {
			t.Errorf("Parse(%q) = %s, want %s", in, trust, want)
		}
	}
	// 10.1.2.3/8은 주소 하나인지 망 전체인지 모호해 거절한다(조용히 넓히면 사용자 망까지 믿게 될 수 있다).
	bad := []string{"", "  ,  ", "10.1.2.3/8", "2001:db8::1/64", "10.0.0.0/33", "10.0.0.0/", "not-an-ip", "10.0.0.256", "fe80::1%eth0", "fe80::/10%eth0", "10.0.0.0/8,oops", "example.com"}
	for _, in := range bad {
		if trust, err := Parse(in); err == nil {
			t.Errorf("Parse(%q) accepted %s", in, trust)
		} else if in != "" && strings.TrimSpace(in) != "" && !strings.Contains(err.Error(), "trusted proxy") {
			t.Errorf("Parse(%q) error does not name the value: %v", in, err)
		}
	}
}

func TestTrustSummaries(t *testing.T) {
	if !(*Trust)(nil).IsLoopbackOnly() || !Loopback().IsLoopbackOnly() {
		t.Error("the default is loopback only")
	}
	if None().IsLoopbackOnly() {
		t.Error("an empty list is not loopback")
	}
	if None().String() != "none" {
		t.Errorf("None = %s", None())
	}
	any, _ := Parse("0.0.0.0/0")
	if !any.TrustsEverything() || Loopback().TrustsEverything() {
		t.Error("only 0.0.0.0/0 or ::/0 trust everything")
	}
	mixed, _ := Parse("127.0.0.1,10.0.0.0/8")
	if mixed.IsLoopbackOnly() {
		t.Error("a list with 10.0.0.0/8 is not loopback only")
	}
	// 넓은 범위: IPv4는 합쳐서 /8 넓이 이상, IPv6는 /48보다 넓은 범위 하나라도.
	broad := map[string]bool{
		"10.0.0.0/8": true, "0.0.0.0/1,128.0.0.0/1": true, "10.0.0.0/9,10.128.0.0/9": true, "2001:db8::/32": true,
		"10.0.0.5,192.168.1.5": false, "172.17.0.0/16": false, "10.0.0.0/9": false, "2001:db8:ffff::/48": false, "127.0.0.1": false,
	}
	for in, want := range broad {
		trust, err := Parse(in)
		if err != nil {
			t.Fatalf("Parse(%q): %v", in, err)
		}
		if trust.Broad() != want {
			t.Errorf("Parse(%q).Broad() = %v, want %v", in, trust.Broad(), want)
		}
	}
}

func TestClientIP(t *testing.T) {
	proxies, err := Parse("10.0.0.0/8,2001:db8:ffff::/48")
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name   string
		trust  *Trust
		remote string
		header http.Header
		want   string
	}{
		{"no headers: the peer", proxies, "10.0.0.2:5000", nil, "10.0.0.2"},
		{"one proxy", proxies, "10.0.0.2:5000", http.Header{"X-Forwarded-For": {"203.0.113.9"}}, "203.0.113.9"},
		{"chain of two trusted proxies", proxies, "10.0.0.2:5000", http.Header{"X-Forwarded-For": {"203.0.113.9, 10.0.0.7"}}, "203.0.113.9"},
		{"forged left part is ignored", proxies, "10.0.0.2:5000", http.Header{"X-Forwarded-For": {"1.1.1.1, 203.0.113.9, 10.0.0.7"}}, "203.0.113.9"},
		{"forged value from an untrusted peer is ignored", proxies, "198.51.100.4:5000", http.Header{"X-Forwarded-For": {"1.1.1.1"}}, "198.51.100.4"},
		{"forged Forwarded from an untrusted peer is ignored", proxies, "198.51.100.4:5000", http.Header{"Forwarded": {"for=1.1.1.1;proto=https"}}, "198.51.100.4"},
		{"loopback is not trusted by this list", proxies, "127.0.0.1:5000", http.Header{"X-Forwarded-For": {"1.1.1.1"}}, "127.0.0.1"},
		{"empty header value", proxies, "10.0.0.2:5000", http.Header{"X-Forwarded-For": {""}}, "10.0.0.2"},
		{"blank first token stops the walk", proxies, "10.0.0.2:5000", http.Header{"X-Forwarded-For": {"203.0.113.9, ,10.0.0.7"}}, "10.0.0.7"},
		{"unknown token stops the walk at the last proxy", proxies, "10.0.0.2:5000", http.Header{"X-Forwarded-For": {"203.0.113.9, unknown"}}, "10.0.0.2"},
		{"garbage in the middle: nothing left of it is believed", proxies, "10.0.0.2:5000", http.Header{"X-Forwarded-For": {"198.51.100.1, garbage, 10.0.0.7"}}, "10.0.0.7"},
		{"several header lines are one list", proxies, "10.0.0.2:5000", http.Header{"X-Forwarded-For": {"1.1.1.1", "203.0.113.9"}}, "203.0.113.9"},
		{"all hops trusted: the leftmost", proxies, "10.0.0.2:5000", http.Header{"X-Forwarded-For": {"10.9.9.9, 10.0.0.7"}}, "10.9.9.9"},
		{"IPv4 with a port", proxies, "10.0.0.2:5000", http.Header{"X-Forwarded-For": {"203.0.113.9:44321"}}, "203.0.113.9"},
		{"IPv6 client", proxies, "10.0.0.2:5000", http.Header{"X-Forwarded-For": {"2001:db8::1234"}}, "2001:db8::1234"},
		{"IPv6 in brackets with a port", proxies, "10.0.0.2:5000", http.Header{"X-Forwarded-For": {"[2001:DB8::1234]:4711"}}, "2001:db8::1234"},
		{"IPv6 proxy peer", proxies, "[2001:db8:ffff::5]:5000", http.Header{"X-Forwarded-For": {"203.0.113.9"}}, "203.0.113.9"},
		{"IPv6 zone is dropped", proxies, "10.0.0.2:5000", http.Header{"X-Forwarded-For": {"fe80::1%eth0"}}, "fe80::1"},
		{"IPv4-mapped IPv6 client is shown as IPv4", proxies, "10.0.0.2:5000", http.Header{"X-Forwarded-For": {"::ffff:203.0.113.9"}}, "203.0.113.9"},
		{"IPv4-mapped peer matches the IPv4 range", proxies, "[::ffff:10.0.0.2]:5000", http.Header{"X-Forwarded-For": {"203.0.113.9"}}, "203.0.113.9"},
		{"Forwarded for= alone", proxies, "10.0.0.2:5000", http.Header{"Forwarded": {`for=203.0.113.9;proto=https;by=10.0.0.2`}}, "203.0.113.9"},
		{"Forwarded IPv6 quoted with a port", proxies, "10.0.0.2:5000", http.Header{"Forwarded": {`for="[2001:db8:cafe::17]:4711"`}}, "2001:db8:cafe::17"},
		{"Forwarded chain", proxies, "10.0.0.2:5000", http.Header{"Forwarded": {`for=1.1.1.1, for=203.0.113.9;proto=https, for=10.0.0.7`}}, "203.0.113.9"},
		{"Forwarded obfuscated identifier", proxies, "10.0.0.2:5000", http.Header{"Forwarded": {`for=_hidden`}}, "10.0.0.2"},
		{"both headers agree", proxies, "10.0.0.2:5000", http.Header{"X-Forwarded-For": {"203.0.113.9"}, "Forwarded": {"for=203.0.113.9"}}, "203.0.113.9"},
		// 프록시가 X-Forwarded-For를 다루면 클라이언트가 실어 보낸 Forwarded는 판정에 끼지 않는다(Caddy는 Forwarded를 그대로 넘긴다).
		{"X-Forwarded-For wins over a forged Forwarded", proxies, "10.0.0.2:5000", http.Header{"X-Forwarded-For": {"203.0.113.9"}, "Forwarded": {"for=1.1.1.1"}}, "203.0.113.9"},
		{"Forwarded is read only without X-Forwarded-For", proxies, "10.0.0.2:5000", http.Header{"Forwarded": {"for=203.0.113.9"}}, "203.0.113.9"},
		{"default list trusts loopback", nil, "127.0.0.1:5000", http.Header{"X-Forwarded-For": {"203.0.113.9"}}, "203.0.113.9"},
		{"default list does not trust the private network", nil, "10.0.0.2:5000", http.Header{"X-Forwarded-For": {"203.0.113.9"}}, "10.0.0.2"},
		{"None trusts nobody", None(), "127.0.0.1:5000", http.Header{"X-Forwarded-For": {"203.0.113.9"}}, "127.0.0.1"},
		{"unix socket peer", proxies, "@", http.Header{"X-Forwarded-For": {"203.0.113.9"}}, "@"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := c.trust.Resolve(request(c.remote, c.header))
			if got := IP(r); got != c.want {
				t.Errorf("IP = %q, want %q", got, c.want)
			}
		})
	}
}

func TestClientIPWalkIsBounded(t *testing.T) {
	proxies, _ := Parse("10.0.0.0/8")
	// 믿는 프록시 주소만 수백 개 이어진 머리글: 상한까지만 읽고 멈춘다(끝까지 가도 결과는 가장 바깥 프록시다).
	hops := strings.Repeat("10.1.1.1, ", 500) + "10.2.2.2"
	r := proxies.Resolve(request("10.0.0.2:1", http.Header{"X-Forwarded-For": {hops}}))
	if got := IP(r); got != "10.1.1.1" && got != "10.2.2.2" {
		t.Errorf("IP = %q", got)
	}
}

func TestUnresolvedRequestNeverTrustsHeaders(t *testing.T) {
	r := request("127.0.0.1:5000", http.Header{"X-Forwarded-For": {"203.0.113.9"}, "X-Forwarded-Proto": {"https"}})
	if got := IP(r); got != "127.0.0.1" {
		t.Errorf("IP without Resolve = %q", got)
	}
	if Secure(r) {
		t.Error("Secure without Resolve must ignore X-Forwarded-Proto")
	}
	r.TLS = &tls.ConnectionState{}
	if !Secure(r) {
		t.Error("a TLS connection is secure even without Resolve")
	}
}

func TestSecure(t *testing.T) {
	proxies, _ := Parse("10.0.0.0/8")
	cases := []struct {
		name   string
		remote string
		header http.Header
		tls    bool
		want   bool
	}{
		{"trusted proxy says https", "10.0.0.2:1", http.Header{"X-Forwarded-Proto": {"https"}}, false, true},
		{"mixed case", "10.0.0.2:1", http.Header{"X-Forwarded-Proto": {"HTTPS"}}, false, true},
		{"trusted proxy says http", "10.0.0.2:1", http.Header{"X-Forwarded-Proto": {"http"}}, false, false},
		{"no header", "10.0.0.2:1", nil, false, false},
		{"untrusted peer claims https", "198.51.100.4:1", http.Header{"X-Forwarded-Proto": {"https"}}, false, false},
		{"rightmost value wins (the nearest proxy)", "10.0.0.2:1", http.Header{"X-Forwarded-Proto": {"https, http"}}, false, false},
		{"rightmost https", "10.0.0.2:1", http.Header{"X-Forwarded-Proto": {"http, https"}}, false, true},
		{"Forwarded proto", "10.0.0.2:1", http.Header{"Forwarded": {"for=203.0.113.9;proto=https"}}, false, true},
		{"X-Forwarded-Proto wins over a forged Forwarded", "10.0.0.2:1", http.Header{"X-Forwarded-Proto": {"http"}, "Forwarded": {"proto=https"}}, false, false},
		{"Forwarded proto is read only without X-Forwarded-Proto", "10.0.0.2:1", http.Header{"Forwarded": {"proto=https"}}, false, true},
		// 프록시가 X-Forwarded-For만 싣는 구성: 클라이언트가 보낸 Forwarded의 proto는 읽지 않는다.
		{"a proxy that sets only X-Forwarded-For hides a forged Forwarded proto", "10.0.0.2:1", http.Header{"X-Forwarded-For": {"203.0.113.9"}, "Forwarded": {"for=1.1.1.1;proto=https"}}, false, false},
		// Forwarded는 가장 오른쪽 단계(가장 가까운 프록시)만 본다.
		{"a forged left Forwarded element does not count", "10.0.0.2:1", http.Header{"Forwarded": {"for=1.1.1.1;proto=https, for=203.0.113.9"}}, false, false},
		{"the rightmost Forwarded element says https", "10.0.0.2:1", http.Header{"Forwarded": {"for=1.1.1.1;proto=http, for=203.0.113.9;proto=https"}}, false, true},
		{"direct TLS", "198.51.100.4:1", nil, true, true},
		{"direct TLS ignores a claim of http", "10.0.0.2:1", http.Header{"X-Forwarded-Proto": {"http"}}, true, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := request(c.remote, c.header)
			if c.tls {
				r.TLS = &tls.ConnectionState{}
			}
			r = proxies.Resolve(r)
			if got := Secure(r); got != c.want {
				t.Errorf("Secure = %v, want %v", got, c.want)
			}
		})
	}
}

func TestInfoFields(t *testing.T) {
	proxies, _ := Parse("10.0.0.0/8")
	r := proxies.Resolve(request("10.0.0.2:1", http.Header{"X-Forwarded-For": {"203.0.113.9"}, "X-Forwarded-Proto": {"https"}}))
	info, ok := Lookup(r)
	if !ok {
		t.Fatal("no info")
	}
	if !info.Proxied || info.Peer != "10.0.0.2" || info.IP != "203.0.113.9" || !info.Secure {
		t.Errorf("info = %+v", info)
	}
	direct := proxies.Resolve(request("198.51.100.4:1", nil))
	if info, _ := Lookup(direct); info.Proxied || info.IP != "198.51.100.4" || info.Peer != "198.51.100.4" {
		t.Errorf("direct info = %+v", info)
	}
}

func TestResolveIsIdempotentAndWrapSetsContext(t *testing.T) {
	proxies, _ := Parse("10.0.0.0/8")
	var seen string
	handler := proxies.Wrap(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = IP(r)
		// 두 번째 해석은 앞의 결과를 바꾸지 않는다(안쪽에서 다른 목록으로 다시 감싸도 첫 판정이 남는다).
		if IP(None().Resolve(r)) != seen {
			t.Error("a second Resolve changed the answer")
		}
	}))
	r := request("10.0.0.2:1", http.Header{"X-Forwarded-For": {"203.0.113.9"}})
	handler.ServeHTTP(httptest.NewRecorder(), r)
	if seen != "203.0.113.9" {
		t.Errorf("handler saw %q", seen)
	}
}

func TestSplitOutsideQuotes(t *testing.T) {
	got := splitOutsideQuotes(`for="a,b";proto=https, for=c`, ',')
	if len(got) != 2 || got[0] != `for="a,b";proto=https` {
		t.Errorf("split = %q", got)
	}
	got = splitOutsideQuotes(`for="a\";b";proto=https`, ';')
	if len(got) != 2 {
		t.Errorf("escaped quote split = %q", got)
	}
}
