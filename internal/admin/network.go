package admin

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/netip"
	"slices"

	"github.com/lawnect/sandboxer/internal/egress"
)

const (
	settingNetwork       = "network"
	secretUpstreamSecret = "upstream_proxy_password"

	maxProxyUser     = 128
	maxProxyPassword = 256

	defaultMaxStreams   = 32
	defaultNewPerSecond = 50
	maxStreamsLimit     = 256
	maxNewPerSecond     = 1000
)

// storedNetwork는 설정 표에 JSON으로 저장하는 값이다. 상위 프록시 암호는 여기에 없다.
type storedNetwork struct {
	ProxyURL     string   `json:"proxyUrl,omitempty"`
	ProxyUser    string   `json:"proxyUser,omitempty"`
	DeniedCIDRs  []string `json:"deniedCidrs"`
	AllowedPorts []int    `json:"allowedPorts"`
	MaxStreams   int      `json:"maxConnectionsPerSession"`
	NewPerSecond int      `json:"maxNewConnectionsPerSecond"`
}

// UpstreamProxyView는 API가 돌려주는 상위 프록시다. 암호는 담지 않고 설정 여부만 알린다.
type UpstreamProxyView struct {
	URL      string `json:"url"`
	Username string `json:"username"`
	// PasswordSet은 암호가 저장돼 있는지다. PasswordUnreadable은 저장은 됐는데 지금 키로 풀 수 없다는 뜻이다.
	PasswordSet        bool `json:"passwordSet"`
	PasswordUnreadable bool `json:"passwordUnreadable,omitempty"`
}

// NetworkView는 네트워크 설정을 API로 돌려주는 모양이다.
type NetworkView struct {
	UpstreamProxy              *UpstreamProxyView `json:"upstreamProxy"`
	DeniedCIDRs                []string           `json:"deniedCidrs"`
	AllowedPorts               []int              `json:"allowedPorts"`
	MaxConnectionsPerSession   int                `json:"maxConnectionsPerSession"`
	MaxNewConnectionsPerSecond int                `json:"maxNewConnectionsPerSecond"`
	UpdatedAt                  string             `json:"updatedAt,omitempty"`
}

// UpstreamProxyInput은 상위 프록시를 바꾸는 요청이다.
// Password가 nil이면 저장된 암호를 그대로 두고, ""이면 암호 없음으로, 값이 있으면 그 값으로 바꾼다.
type UpstreamProxyInput struct {
	URL      string  `json:"url"`
	Username string  `json:"username"`
	Password *string `json:"password"`
}

// NetworkInput은 네트워크 설정을 바꾸는 요청이다. UpstreamProxy가 nil이면 상위 프록시를 쓰지 않는다.
type NetworkInput struct {
	UpstreamProxy              *UpstreamProxyInput `json:"upstreamProxy"`
	DeniedCIDRs                []string            `json:"deniedCidrs"`
	AllowedPorts               []int               `json:"allowedPorts"`
	MaxConnectionsPerSession   int                 `json:"maxConnectionsPerSession"`
	MaxNewConnectionsPerSecond int                 `json:"maxNewConnectionsPerSecond"`
}

func defaultNetwork() storedNetwork {
	return storedNetwork{DeniedCIDRs: []string{}, AllowedPorts: []int{80, 443}, MaxStreams: defaultMaxStreams, NewPerSecond: defaultNewPerSecond}
}

func (s *Store) readNetwork(ctx context.Context, q execer) (storedNetwork, string, error) {
	value, found, err := s.getSetting(ctx, q, settingNetwork)
	if err != nil || !found {
		return defaultNetwork(), "", err
	}
	stored := defaultNetwork()
	if err := json.Unmarshal([]byte(value), &stored); err != nil {
		return stored, "", fmt.Errorf("stored network settings are unreadable: %w", err)
	}
	var updated string
	_ = q.QueryRowContext(ctx, "SELECT updated_at FROM settings WHERE key = ?", settingNetwork).Scan(&updated)
	return stored, updated, nil
}

func (s *Store) networkView(ctx context.Context, q execer, stored storedNetwork, updated string) (NetworkView, error) {
	view := NetworkView{
		DeniedCIDRs:                emptyIfNil(stored.DeniedCIDRs),
		AllowedPorts:               stored.AllowedPorts,
		MaxConnectionsPerSession:   stored.MaxStreams,
		MaxNewConnectionsPerSecond: stored.NewPerSecond,
		UpdatedAt:                  updated,
	}
	if stored.ProxyURL != "" {
		proxy := &UpstreamProxyView{URL: stored.ProxyURL, Username: stored.ProxyUser}
		set, err := s.hasSecret(ctx, q, secretUpstreamSecret)
		if err != nil {
			return view, err
		}
		proxy.PasswordSet = set
		if set {
			if _, _, err := s.getSecret(ctx, q, secretUpstreamSecret); err != nil {
				slog.Error("the stored upstream proxy password cannot be decrypted; enter it again in the console", "error", err)
				proxy.PasswordUnreadable = true
			}
		}
		view.UpstreamProxy = proxy
	}
	return view, nil
}

// Network는 저장된 네트워크 설정을 돌려준다(없으면 기본값).
func (s *Store) Network(ctx context.Context) (NetworkView, error) {
	stored, updated, err := s.readNetwork(ctx, s.db)
	if err != nil {
		return NetworkView{}, err
	}
	return s.networkView(ctx, s.db, stored, updated)
}

// Policy는 저장된 설정으로 Wisp가 읽는 정책을 만든다. 서버가 뜰 때와 설정을 저장한 뒤에 부른다.
// 상위 프록시 암호를 풀 수 없으면 암호 없이 프록시를 쓰도록 하고 로그에 남긴다(프록시가 인증을 요구하면 연결이 실패한다).
func (s *Store) Policy(ctx context.Context) (*egress.Policy, error) {
	stored, _, err := s.readNetwork(ctx, s.db)
	if err != nil {
		return nil, err
	}
	return s.buildPolicy(ctx, s.db, stored)
}

func (s *Store) buildPolicy(ctx context.Context, q execer, stored storedNetwork) (*egress.Policy, error) {
	policy := &egress.Policy{MaxStreams: stored.MaxStreams, NewPerSecond: stored.NewPerSecond}
	for _, port := range stored.AllowedPorts {
		policy.Ports = append(policy.Ports, uint16(port))
	}
	for _, text := range stored.DeniedCIDRs {
		prefix, err := netip.ParsePrefix(text)
		if err != nil {
			return nil, fmt.Errorf("stored denied range %q: %w", text, err)
		}
		policy.Deny = append(policy.Deny, prefix)
	}
	if stored.ProxyURL != "" {
		_, address, perr := normalizeProxyURL("upstreamProxy.url", stored.ProxyURL)
		if perr != nil {
			return nil, fmt.Errorf("stored upstream proxy %q: %w", stored.ProxyURL, perr)
		}
		upstream := &egress.Upstream{Address: address, Username: stored.ProxyUser}
		password, found, err := s.getSecret(ctx, q, secretUpstreamSecret)
		if err != nil {
			slog.Error("the upstream proxy password cannot be decrypted, so connections are made without it", "error", err)
		} else if found {
			upstream.Password = password
		}
		policy.Upstream = upstream
	}
	return policy, nil
}

// UpdateNetwork는 네트워크 설정을 검증해 저장하고, 암호화한 비밀값과 변경 기록을 같은 트랜잭션에 넣는다.
// 돌려주는 정책은 커밋 뒤 호출하는 쪽이 egress.Holder에 넣는다.
func (s *Store) UpdateNetwork(ctx context.Context, who Actor, in NetworkInput) (NetworkView, *egress.Policy, *Error) {
	ports, e := normalizePorts("allowedPorts", in.AllowedPorts)
	if e != nil {
		return NetworkView{}, nil, e
	}
	prefixes, e := normalizeCIDRs("deniedCidrs", in.DeniedCIDRs)
	if e != nil {
		return NetworkView{}, nil, e
	}
	if in.MaxConnectionsPerSession < 1 || in.MaxConnectionsPerSession > maxStreamsLimit {
		return NetworkView{}, nil, invalid("maxConnectionsPerSession", "out_of_range", fmt.Sprintf("connections per session must be between 1 and %d", maxStreamsLimit))
	}
	if in.MaxNewConnectionsPerSecond < 1 || in.MaxNewConnectionsPerSecond > maxNewPerSecond {
		return NetworkView{}, nil, invalid("maxNewConnectionsPerSecond", "out_of_range", fmt.Sprintf("new connections per second must be between 1 and %d", maxNewPerSecond))
	}
	next := storedNetwork{DeniedCIDRs: []string{}, MaxStreams: in.MaxConnectionsPerSession, NewPerSecond: in.MaxNewConnectionsPerSecond}
	for _, p := range ports {
		next.AllowedPorts = append(next.AllowedPorts, int(p))
	}
	for _, p := range prefixes {
		next.DeniedCIDRs = append(next.DeniedCIDRs, p.String())
	}
	if in.UpstreamProxy != nil {
		normalized, _, e := normalizeProxyURL("upstreamProxy.url", in.UpstreamProxy.URL)
		if e != nil {
			return NetworkView{}, nil, e
		}
		if e := checkProxyCredential("upstreamProxy.username", in.UpstreamProxy.Username, false, maxProxyUser); e != nil {
			return NetworkView{}, nil, e
		}
		if in.UpstreamProxy.Password != nil {
			if e := checkProxyCredential("upstreamProxy.password", *in.UpstreamProxy.Password, true, maxProxyPassword); e != nil {
				return NetworkView{}, nil, e
			}
		}
		next.ProxyURL, next.ProxyUser = normalized, in.UpstreamProxy.Username
	}
	var view NetworkView
	var policy *egress.Policy
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		before, _, err := s.readNetwork(ctx, tx)
		if err != nil {
			return err
		}
		hadPassword, err := s.hasSecret(ctx, tx, secretUpstreamSecret)
		if err != nil {
			return err
		}
		passwordChanged := false
		switch {
		case in.UpstreamProxy == nil:
			if hadPassword {
				passwordChanged = true
				if err := s.deleteSecret(ctx, tx, secretUpstreamSecret); err != nil {
					return err
				}
			}
		case in.UpstreamProxy.Password != nil && *in.UpstreamProxy.Password == "":
			if hadPassword {
				passwordChanged = true
				if err := s.deleteSecret(ctx, tx, secretUpstreamSecret); err != nil {
					return err
				}
			}
		case in.UpstreamProxy.Password != nil:
			passwordChanged = true
			if err := s.putSecret(ctx, tx, secretUpstreamSecret, *in.UpstreamProxy.Password); err != nil {
				return err
			}
		}
		changed := changedNetworkFields(before, next, passwordChanged)
		encoded, err := json.Marshal(next)
		if err != nil {
			return err
		}
		if len(changed) > 0 {
			if err := s.putSetting(ctx, tx, settingNetwork, string(encoded)); err != nil {
				return err
			}
			// 변경 기록에는 바뀐 칸 이름과 비밀이 아닌 값만 남긴다. 암호는 바뀌었는지만 적는다.
			detail := map[string]any{"changed": changed}
			if next.ProxyURL != "" {
				detail["upstreamProxy"] = next.ProxyURL
			}
			if passwordChanged {
				detail["passwordChanged"] = true
			}
			if err := s.appendAudit(ctx, tx, who, "network.update", "", detail, outcomeOK); err != nil {
				return err
			}
		}
		stored, updated, err := s.readNetwork(ctx, tx)
		if err != nil {
			return err
		}
		if view, err = s.networkView(ctx, tx, stored, updated); err != nil {
			return err
		}
		policy, err = s.buildPolicy(ctx, tx, stored)
		return err
	})
	if err != nil {
		return NetworkView{}, nil, asError(err)
	}
	return view, policy, nil
}

func changedNetworkFields(before, after storedNetwork, passwordChanged bool) []string {
	var changed []string
	if before.ProxyURL != after.ProxyURL || before.ProxyUser != after.ProxyUser || passwordChanged {
		changed = append(changed, "upstreamProxy")
	}
	if !slices.Equal(before.DeniedCIDRs, after.DeniedCIDRs) {
		changed = append(changed, "deniedCidrs")
	}
	if !slices.Equal(before.AllowedPorts, after.AllowedPorts) {
		changed = append(changed, "allowedPorts")
	}
	if before.MaxStreams != after.MaxStreams || before.NewPerSecond != after.NewPerSecond {
		changed = append(changed, "sessionLimits")
	}
	return changed
}
