package proxy

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"

	"github.com/lawnect/sandboxer/internal/egress"
)

func guestDNSRequest(name string) *http.Request {
	req := httptest.NewRequest("GET", "/dns?name="+name, nil)
	req.Header.Set("X-Guest-DNS", "1")
	return req
}

func TestGuestDNS(t *testing.T) {
	for _, tc := range []struct {
		name string
		ips  []string
		want string
	}{
		{"public", []string{"1.1.1.1", "2606:4700:4700::1111"}, "[\"1.1.1.1\"]"},
		{"mixed", []string{"1.1.1.1", "fd00::1"}, "[]"},
		{"metadata", []string{"169.254.169.254"}, "[]"},
		{"mapped", []string{"::ffff:1.1.1.1"}, "[]"},
		{"self", []string{"8.8.8.8"}, "[]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			resolve := func(context.Context, string) ([]netip.Addr, error) {
				calls++
				var ips []netip.Addr
				for _, s := range tc.ips {
					ips = append(ips, netip.MustParseAddr(s))
				}
				return ips, nil
			}
			handler := &DNS{Connector: &Connector{Resolve: resolve, Own: StaticOwn(netip.MustParseAddr("8.8.8.8"))}, Egress: egress.NewHolder(nil)}
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, guestDNSRequest("sample.test"))
			if rec.Code != 200 || strings.TrimSpace(rec.Body.String()) != tc.want || calls != 1 {
				t.Fatalf("status %d answers %q calls %d", rec.Code, rec.Body.String(), calls)
			}
		})
	}
}

func TestGuestDNSRequiresTheGuestHeaderAndAuthorization(t *testing.T) {
	handler := &DNS{Connector: &Connector{}, Egress: egress.NewHolder(nil)}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest("GET", "/dns?name=a.test", nil))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("request without the guest header: %d", rec.Code)
	}
	handler.Authorize = func(*http.Request) error { return http.ErrNoCookie }
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, guestDNSRequest("a.test"))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthorized request: %d", rec.Code)
	}
}

// TestGuestDNSInUpstreamModeNeverResolvesAndPassesNamesAsVirtual은 상위 프록시 모드에서 서버가 이름을 풀지 않고
// 통과한 이름에는 null(가상 주소를 쓰라는 뜻), 거절한 이름에는 빈 배열을 돌려줌을 본다.
func TestGuestDNSInUpstreamModeNeverResolvesAndPassesNamesAsVirtual(t *testing.T) {
	resolved := false
	holder := egress.NewHolder(&egress.Policy{Ports: []uint16{80, 443}, MaxStreams: 32, NewPerSecond: 10, Upstream: &egress.Upstream{Address: "127.0.0.1:3128"}})
	handler := &DNS{Connector: &Connector{Resolve: func(context.Context, string) ([]netip.Addr, error) { resolved = true; return nil, nil }}, Egress: holder}
	for name, want := range map[string]string{
		"example.com": "null", "Sub.Example.org": "null",
		"localhost": "[]", "db.internal": "[]", "intranet": "[]", "2130706433": "[]", "1.2.3.4": "[]",
	} {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, guestDNSRequest(name))
		if rec.Code != 200 || strings.TrimSpace(rec.Body.String()) != want {
			t.Errorf("%s: status %d body %q, want %s", name, rec.Code, rec.Body.String(), want)
		}
	}
	if resolved {
		t.Fatal("the server resolved a name in upstream mode")
	}
	// 콘솔에서 상위 프록시를 끄면 같은 핸들러가 다음 질의부터 직접 풀이로 돌아간다.
	holder.Set(egress.Default())
	handler.Connector.Resolve = func(context.Context, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, guestDNSRequest("example.com"))
	if strings.TrimSpace(rec.Body.String()) != `["93.184.216.34"]` {
		t.Fatalf("after the upstream proxy was removed: %q", rec.Body.String())
	}
}
