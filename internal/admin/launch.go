package admin

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"slices"
	"strings"
)

// 이 파일은 샌드박스 페이지가 호스트에 붙는 데 쓰는 두 주소(로그인 왕복 주소와 WebSocket 주소)와,
// 페이지가 호스트 id로 읽는 공개 정보를 다룬다.
//
// ## 불변식
//   - 두 주소는 그 호스트의 허용 출처 안에 있어야 한다. 페이지가 아무 주소로나 이끌려 가지 않는다.
//   - 공개 정보에는 이름과 두 주소뿐이다. 키·출처·사용 여부는 내보내지 않는다.
//   - 꺼진 호스트와 없는 호스트는 같은 답이다(호스트 id가 있는지 알아내는 데 쓰이지 않게).

// PublicHost는 페이지가 호스트 id로 받는 공개 정보다.
type PublicHost struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	AuthorizeURL string `json:"authorizeUrl"`
	WebSocketURL string `json:"websocketUrl"`
}

// ErrNotLaunchable은 호스트가 없거나, 꺼져 있거나, 아직 시작 주소를 채우지 않았다는 뜻이다.
var ErrNotLaunchable = errors.New("host cannot be launched")

// HostsVersion은 호스트 설정이 바뀔 때마다 오르는 번호다. 화면 서버가 CSP를 다시 만들 때를 이 값으로 안다.
func (s *Store) HostsVersion() uint64 { return s.hostsVer.Load() }

func scopedLoopback(u *url.URL) bool { return loopbackName(strings.ToLower(u.Hostname())) }

// normalizeLaunchURL은 로그인 왕복 주소(authorize=true)나 WebSocket 주소를 확인한다.
// 주소의 출처(WebSocket은 ws→http, wss→https로 바꾼 출처)가 허용 출처 목록 안에 있어야 한다.
func normalizeLaunchURL(field, raw string, origins []string, authorize bool) (string, *Error) {
	text := strings.TrimSpace(raw)
	if text == "" {
		return "", invalid(field, "required", "an address is required")
	}
	if len(text) > 500 {
		return "", invalid(field, "too_long", "the address is too long")
	}
	u, err := url.Parse(text)
	if err != nil || u.Host == "" || u.Opaque != "" {
		return "", invalid(field, "launch_url_format", "the address is not a valid URL")
	}
	if u.User != nil || u.Fragment != "" {
		return "", invalid(field, "launch_url_format", "the address must not contain credentials or a fragment")
	}
	scheme := u.Scheme
	if !authorize {
		switch u.Scheme {
		case "wss":
			scheme = "https"
		case "ws":
			scheme = "http"
		default:
			return "", invalid(field, "launch_url_scheme", "the address must start with wss://")
		}
	} else if u.Scheme != "https" && u.Scheme != "http" {
		return "", invalid(field, "launch_url_scheme", "the address must start with https://")
	}
	if scheme == "http" && !scopedLoopback(u) {
		if authorize {
			return "", invalid(field, "launch_url_scheme", "the address must start with https://")
		}
		return "", invalid(field, "launch_url_scheme", "the address must start with wss://")
	}
	origin, e := normalizeOrigin(field, scheme+"://"+u.Host)
	if e != nil {
		return "", invalid(field, "launch_url_format", "the address is not a valid URL")
	}
	if !slices.Contains(origins, origin) {
		return "", invalid(field, "launch_url_origin", "the address is not on one of the allowed addresses")
	}
	if parsedOrigin, err := url.Parse(origin); err == nil && parsedOrigin.Host != "" {
		u.Host = parsedOrigin.Host
	}
	return u.String(), nil
}

// normalizeLaunchURLs는 두 주소를 한 번에 확인한다.
func normalizeLaunchURLs(origins []string, authorize, websocket string) (string, string, *Error) {
	a, e := normalizeLaunchURL("authorizeUrl", authorize, origins, true)
	if e != nil {
		return "", "", e
	}
	w, e := normalizeLaunchURL("websocketUrl", websocket, origins, false)
	if e != nil {
		return "", "", e
	}
	return a, w, nil
}

// PublicHost는 페이지에 보여 줄 호스트 정보를 돌려준다. 호스트가 없거나, 꺼졌거나, 주소가 비어 있으면 [ErrNotLaunchable]이다.
func (s *Store) PublicHost(ctx context.Context, id string) (PublicHost, error) {
	var p PublicHost
	var enabled int
	err := s.db.QueryRowContext(ctx, "SELECT id, name, enabled, authorize_url, websocket_url FROM hosts WHERE id = ?", id).
		Scan(&p.ID, &p.Name, &enabled, &p.AuthorizeURL, &p.WebSocketURL)
	if errors.Is(err, sql.ErrNoRows) {
		return PublicHost{}, ErrNotLaunchable
	}
	if err != nil {
		return PublicHost{}, err
	}
	if enabled == 0 || p.AuthorizeURL == "" || p.WebSocketURL == "" {
		return PublicHost{}, ErrNotLaunchable
	}
	return p, nil
}

// WebSocketOrigins는 사용 중인 호스트들의 WebSocket 출처(wss://example.com 꼴)를 중복 없이 정렬해 돌려준다.
// 페이지의 CSP connect-src가 이 출처들만 더 허용한다.
func (s *Store) WebSocketOrigins(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT websocket_url FROM hosts WHERE enabled = 1 AND websocket_url <> ''")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		u, err := url.Parse(raw)
		if err != nil || u.Host == "" {
			continue
		}
		origin := u.Scheme + "://" + strings.ToLower(u.Host)
		if !slices.Contains(out, origin) {
			out = append(out, origin)
		}
	}
	slices.Sort(out)
	return out, rows.Err()
}
