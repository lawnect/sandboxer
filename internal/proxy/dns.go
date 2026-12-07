package proxy

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/netip"
	"time"

	"github.com/lawnect/sandboxer/internal/clientaddr"
	"github.com/lawnect/sandboxer/internal/egress"
)

// DNS는 게스트 DNS 질의(/dns?name=)에 답하는 핸들러다.
//
// ## 목적
//   - 직접 연결: 서버가 이름을 한 번 풀고, 모든 답을 검사한 뒤 IPv4 주소만 돌려준다.
//   - 상위 프록시: 서버는 이름을 풀지 않는다. 이름 규칙을 통과한 이름에는 JSON `null`을 돌려 SDK의 가상 주소를 쓰게 하고,
//     그 가상 주소로 오는 연결은 Wisp가 이름으로 받아 상위 프록시에 이름으로 CONNECT한다.
//
// ## 불변식
//   - 거절된 이름은 빈 배열(없는 이름)로 답한다. 이유는 서버 로그에만 남는다.
//   - 정책은 요청마다 읽으므로 콘솔에서 상위 프록시를 켜거나 꺼도 다음 질의부터 바뀐다.
type DNS struct {
	Connector *Connector
	Egress    *egress.Holder
	// Authorize는 질의를 보낸 요청이 허용되는지 본다. 운영 모드는 프록시 세션을 확인한다. nil이면 모두 허용한다.
	Authorize func(r *http.Request) error
}

func (d *DNS) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet || r.Header.Get("X-Guest-DNS") != "1" {
		http.Error(w, "invalid DNS request", http.StatusForbidden)
		return
	}
	if d.Authorize != nil {
		if err := d.Authorize(r); err != nil {
			slog.Warn("guest DNS refused: no valid proxy session", "reason", err, "ip", clientaddr.IP(r))
			http.Error(w, "proxy session required", http.StatusUnauthorized)
			return
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	name := r.URL.Query().Get("name")
	pol := d.Egress.Policy()
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	if pol.Upstream != nil {
		if reason := d.upstreamAnswer(name); reason != "" {
			slog.Warn("guest DNS name refused", "reason", reason, "name", logName(name))
			json.NewEncoder(w).Encode([]string{})
			return
		}
		json.NewEncoder(w).Encode(nil)
		return
	}
	ips, err := d.Connector.CheckedAddresses(ctx, name, pol)
	if err != nil && !errors.Is(err, ErrDenied) && !errors.Is(err, ErrNoAddress) {
		slog.Warn("guest DNS lookup failed", "error", err, "name", logName(name))
		http.Error(w, "DNS lookup failed", http.StatusBadGateway)
		return
	}
	if errors.Is(err, ErrDenied) {
		slog.Warn("guest DNS name refused", "reason", err, "name", logName(name))
	}
	// 가상 네트워크는 IPv4다. 모든 A·AAAA 레코드가 검사를 통과한 뒤 A만 반환한다.
	answers := []string{}
	for _, ip := range ips {
		if ip.Is4() {
			answers = append(answers, ip.String())
		}
	}
	json.NewEncoder(w).Encode(answers)
}

// upstreamAnswer는 상위 프록시 모드에서 이름을 거절하는 이유를 돌려준다. 통과하면 빈 문자열이다.
func (d *DNS) upstreamAnswer(name string) string {
	if _, err := netip.ParseAddr(name); err == nil {
		return "a numeric address is not a name"
	}
	return NameDenial(normalizeName(name))
}

// logName은 로그에 남길 이름을 줄인다. 이름 자체는 게스트가 정한 값이라 길이를 제한한다.
func logName(name string) string {
	const limit = 120
	if len(name) > limit {
		return name[:limit] + "..."
	}
	return name
}
