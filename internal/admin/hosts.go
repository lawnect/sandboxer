package admin

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
)

const maxKeysPerHost = 20

// HostKey는 호스트가 JWT에 서명할 때 쓰는 공개키 하나다.
type HostKey struct {
	KID        string `json:"kid"`
	Algorithm  string `json:"algorithm"`
	Thumbprint string `json:"thumbprint"`
	JWK        string `json:"jwk"`
	CreatedAt  string `json:"createdAt"`
}

// Host는 이 배포가 받아 주는 호스트 하나다.
type Host struct {
	ID      string   `json:"id"`
	Name    string   `json:"name"`
	Origins []string `json:"origins"`
	// AuthorizeURL은 호스트가 이용자를 알아보고 일회용 코드를 돌려주는 주소, WebSocketURL은 페이지가 붙는 주소다.
	// 둘 다 허용 출처 안에 있어야 한다.
	AuthorizeURL string    `json:"authorizeUrl"`
	WebSocketURL string    `json:"websocketUrl"`
	Enabled      bool      `json:"enabled"`
	Keys         []HostKey `json:"keys"`
	CreatedAt    string    `json:"createdAt"`
	UpdatedAt    string    `json:"updatedAt"`
}

// KeyInput은 키를 더하는 요청이다. KID를 비우면 JWK 안의 kid를 쓴다.
type KeyInput struct {
	KID       string `json:"kid"`
	PublicKey string `json:"publicKey"`
}

// HostInput은 호스트를 만드는 요청이다.
type HostInput struct {
	ID           string     `json:"id"`
	Name         string     `json:"name"`
	Origins      []string   `json:"origins"`
	AuthorizeURL string     `json:"authorizeUrl"`
	WebSocketURL string     `json:"websocketUrl"`
	Enabled      *bool      `json:"enabled"`
	Keys         []KeyInput `json:"keys"`
}

// HostUpdate는 호스트 기본 정보를 고치는 요청이다. ID는 바꿀 수 없다.
type HostUpdate struct {
	Name         string   `json:"name"`
	Origins      []string `json:"origins"`
	AuthorizeURL string   `json:"authorizeUrl"`
	WebSocketURL string   `json:"websocketUrl"`
	Enabled      bool     `json:"enabled"`
}

func scanHost(row interface{ Scan(...any) error }) (Host, error) {
	var h Host
	var origins string
	var enabled int
	if err := row.Scan(&h.ID, &h.Name, &origins, &h.AuthorizeURL, &h.WebSocketURL, &enabled, &h.CreatedAt, &h.UpdatedAt); err != nil {
		return Host{}, err
	}
	if err := json.Unmarshal([]byte(origins), &h.Origins); err != nil {
		return Host{}, fmt.Errorf("host %s has unreadable origins: %w", h.ID, err)
	}
	h.Enabled = enabled != 0
	h.Keys = []HostKey{}
	return h, nil
}

func (s *Store) hostKeys(ctx context.Context, q execer, hostID string) ([]HostKey, error) {
	rows, err := q.QueryContext(ctx, "SELECT kid, algorithm, thumbprint, jwk, created_at FROM host_keys WHERE host_id = ? ORDER BY created_at, kid", hostID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	keys := []HostKey{}
	for rows.Next() {
		var k HostKey
		if err := rows.Scan(&k.KID, &k.Algorithm, &k.Thumbprint, &k.JWK, &k.CreatedAt); err != nil {
			return nil, err
		}
		keys = append(keys, k)
	}
	return keys, rows.Err()
}

func (s *Store) loadHost(ctx context.Context, q execer, id string) (Host, *Error) {
	h, err := scanHost(q.QueryRowContext(ctx, "SELECT id, name, origins, authorize_url, websocket_url, enabled, created_at, updated_at FROM hosts WHERE id = ?", id))
	if errors.Is(err, sql.ErrNoRows) {
		return Host{}, notFound("host")
	}
	if err != nil {
		return Host{}, internal(err)
	}
	if h.Keys, err = s.hostKeys(ctx, q, id); err != nil {
		return Host{}, internal(err)
	}
	return h, nil
}

// ListHosts는 모든 호스트를 ID순으로 돌려준다.
func (s *Store) ListHosts(ctx context.Context) ([]Host, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT id, name, origins, authorize_url, websocket_url, enabled, created_at, updated_at FROM hosts ORDER BY id")
	if err != nil {
		return nil, err
	}
	hosts := []Host{}
	for rows.Next() {
		h, err := scanHost(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		hosts = append(hosts, h)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	for i := range hosts {
		if hosts[i].Keys, err = s.hostKeys(ctx, s.db, hosts[i].ID); err != nil {
			return nil, err
		}
	}
	return hosts, nil
}

// GetHost는 호스트 하나를 돌려준다.
func (s *Store) GetHost(ctx context.Context, id string) (Host, *Error) {
	return s.loadHost(ctx, s.db, id)
}

// CountHosts는 호스트 수와 사용 중인 수를 돌려준다.
func (s *Store) CountHosts(ctx context.Context) (total, enabled int, err error) {
	err = s.db.QueryRowContext(ctx, "SELECT COUNT(*), COALESCE(SUM(enabled), 0) FROM hosts").Scan(&total, &enabled)
	return
}

func (s *Store) insertKey(ctx context.Context, q execer, hostID string, key ParsedKey) *Error {
	var clash int
	if err := q.QueryRowContext(ctx, "SELECT COUNT(*) FROM host_keys WHERE host_id = ? AND kid = ?", hostID, key.KID).Scan(&clash); err != nil {
		return internal(err)
	}
	if clash > 0 {
		return conflict("kid_taken", "this host already has a key with this ID")
	}
	if err := q.QueryRowContext(ctx, "SELECT COUNT(*) FROM host_keys WHERE host_id = ? AND thumbprint = ?", hostID, key.Thumbprint).Scan(&clash); err != nil {
		return internal(err)
	}
	if clash > 0 {
		return conflict("key_duplicate", "this host already has this key under another ID")
	}
	var count int
	if err := q.QueryRowContext(ctx, "SELECT COUNT(*) FROM host_keys WHERE host_id = ?", hostID).Scan(&count); err != nil {
		return internal(err)
	}
	if count >= maxKeysPerHost {
		return conflict("too_many_keys", fmt.Sprintf("a host can have at most %d keys", maxKeysPerHost))
	}
	_, err := q.ExecContext(ctx, `INSERT INTO host_keys(host_id, kid, algorithm, jwk, thumbprint, created_at) VALUES (?, ?, ?, ?, ?, ?)`,
		hostID, key.KID, key.Algorithm, key.JWK, key.Thumbprint, stamp(s.now()))
	if err != nil {
		return internal(err)
	}
	return nil
}

// CreateHost는 호스트를 만든다. 키를 함께 받으면 모두 검증한 뒤 한 번에 저장한다.
func (s *Store) CreateHost(ctx context.Context, who Actor, in HostInput) (Host, *Error) {
	if e := checkHostID("id", in.ID); e != nil {
		return Host{}, e
	}
	if e := checkDisplayName("name", in.Name); e != nil {
		return Host{}, e
	}
	origins, e := normalizeOrigins("origins", in.Origins)
	if e != nil {
		return Host{}, e
	}
	authorizeURL, websocketURL, e := normalizeLaunchURLs(origins, in.AuthorizeURL, in.WebSocketURL)
	if e != nil {
		return Host{}, e
	}
	if len(in.Keys) > maxKeysPerHost {
		return Host{}, invalid("keys", "too_many", fmt.Sprintf("a host can have at most %d keys", maxKeysPerHost))
	}
	keys := make([]ParsedKey, 0, len(in.Keys))
	for i, k := range in.Keys {
		parsed, e := parsePublicKey(fmt.Sprintf("keys[%d].publicKey", i), k.PublicKey, k.KID)
		if e != nil {
			return Host{}, e
		}
		if slices.ContainsFunc(keys, func(o ParsedKey) bool { return o.KID == parsed.KID }) {
			return Host{}, invalid(fmt.Sprintf("keys[%d].kid", i), "duplicate", "this key ID is listed twice")
		}
		keys = append(keys, parsed)
	}
	enabled := in.Enabled == nil || *in.Enabled
	encoded, err := json.Marshal(origins)
	if err != nil {
		return Host{}, internal(err)
	}
	now := stamp(s.now())
	var failure *Error
	var created Host
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		var taken int
		if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM hosts WHERE id = ?", in.ID).Scan(&taken); err != nil {
			return err
		}
		if taken > 0 {
			failure = conflict("host_id_taken", "a host with this ID already exists")
			return nil
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO hosts(id, name, origins, authorize_url, websocket_url, enabled, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			in.ID, in.Name, string(encoded), authorizeURL, websocketURL, boolInt(enabled), now, now); err != nil {
			return err
		}
		for _, key := range keys {
			if failure = s.insertKey(ctx, tx, in.ID, key); failure != nil {
				return failure // 호스트 행까지 되돌린다
			}
		}
		detail := map[string]any{"name": in.Name, "origins": origins, "authorizeUrl": authorizeURL, "websocketUrl": websocketURL, "enabled": enabled, "keys": len(keys)}
		if err := s.appendAudit(ctx, tx, who, "host.create", in.ID, detail, outcomeOK); err != nil {
			return err
		}
		var loadErr *Error
		if created, loadErr = s.loadHost(ctx, tx, in.ID); loadErr != nil {
			return loadErr
		}
		return nil
	})
	if failure != nil {
		return Host{}, failure
	}
	if err != nil {
		return Host{}, asError(err)
	}
	s.hostsVer.Add(1) // 새 호스트는 아무것도 끊지 않으므로 알림 함수는 부르지 않고 번호만 올린다.
	return created, nil
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// UpdateHost는 이름, 허용 출처, 사용 여부를 고친다. 바뀐 칸이 없으면 기록 없이 그대로 돌려준다.
func (s *Store) UpdateHost(ctx context.Context, who Actor, id string, in HostUpdate) (Host, *Error) {
	if e := checkDisplayName("name", in.Name); e != nil {
		return Host{}, e
	}
	origins, e := normalizeOrigins("origins", in.Origins)
	if e != nil {
		return Host{}, e
	}
	authorizeURL, websocketURL, e := normalizeLaunchURLs(origins, in.AuthorizeURL, in.WebSocketURL)
	if e != nil {
		return Host{}, e
	}
	encoded, err := json.Marshal(origins)
	if err != nil {
		return Host{}, internal(err)
	}
	var result Host
	changedAny := false
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		before, loadErr := s.loadHost(ctx, tx, id)
		if loadErr != nil {
			return loadErr
		}
		var changed []string
		if before.Name != in.Name {
			changed = append(changed, "name")
		}
		if !slices.Equal(before.Origins, origins) {
			changed = append(changed, "origins")
		}
		if before.AuthorizeURL != authorizeURL {
			changed = append(changed, "authorizeUrl")
		}
		if before.WebSocketURL != websocketURL {
			changed = append(changed, "websocketUrl")
		}
		if before.Enabled != in.Enabled {
			changed = append(changed, "enabled")
		}
		result = before
		if len(changed) == 0 {
			return nil
		}
		changedAny = true
		if _, err := tx.ExecContext(ctx, "UPDATE hosts SET name = ?, origins = ?, authorize_url = ?, websocket_url = ?, enabled = ?, updated_at = ? WHERE id = ?",
			in.Name, string(encoded), authorizeURL, websocketURL, boolInt(in.Enabled), stamp(s.now()), id); err != nil {
			return err
		}
		detail := map[string]any{"changed": changed}
		if slices.Contains(changed, "enabled") {
			detail["enabled"] = in.Enabled
		}
		if slices.Contains(changed, "origins") {
			detail["origins"] = origins
		}
		if slices.Contains(changed, "authorizeUrl") {
			detail["authorizeUrl"] = authorizeURL
		}
		if slices.Contains(changed, "websocketUrl") {
			detail["websocketUrl"] = websocketURL
		}
		if err := s.appendAudit(ctx, tx, who, "host.update", id, detail, outcomeOK); err != nil {
			return err
		}
		var reload *Error
		if result, reload = s.loadHost(ctx, tx, id); reload != nil {
			return reload
		}
		return nil
	})
	if err != nil {
		return Host{}, asError(err)
	}
	if changedAny {
		s.notifyHostsChanged()
	}
	return result, nil
}

// DeleteHost는 호스트와 그 키를 지운다.
func (s *Store) DeleteHost(ctx context.Context, who Actor, id string) *Error {
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		host, loadErr := s.loadHost(ctx, tx, id)
		if loadErr != nil {
			return loadErr
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM hosts WHERE id = ?", id); err != nil {
			return err
		}
		return s.appendAudit(ctx, tx, who, "host.delete", id, map[string]any{"name": host.Name, "keys": len(host.Keys)}, outcomeOK)
	})
	if err != nil {
		return asError(err)
	}
	s.notifyHostsChanged()
	return nil
}

// AddHostKey는 공개키 하나를 더한다.
func (s *Store) AddHostKey(ctx context.Context, who Actor, hostID string, in KeyInput) (Host, *Error) {
	key, e := parsePublicKey("publicKey", in.PublicKey, in.KID)
	if e != nil {
		return Host{}, e
	}
	var result Host
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		if _, loadErr := s.loadHost(ctx, tx, hostID); loadErr != nil {
			return loadErr
		}
		if e := s.insertKey(ctx, tx, hostID, key); e != nil {
			return e
		}
		if _, err := tx.ExecContext(ctx, "UPDATE hosts SET updated_at = ? WHERE id = ?", stamp(s.now()), hostID); err != nil {
			return err
		}
		detail := map[string]any{"kid": key.KID, "algorithm": key.Algorithm, "thumbprint": key.Thumbprint}
		if err := s.appendAudit(ctx, tx, who, "host.key_add", hostID, detail, outcomeOK); err != nil {
			return err
		}
		var reload *Error
		if result, reload = s.loadHost(ctx, tx, hostID); reload != nil {
			return reload
		}
		return nil
	})
	if err != nil {
		return Host{}, asError(err)
	}
	return result, nil
}

// RemoveHostKey는 kid의 공개키를 지운다.
func (s *Store) RemoveHostKey(ctx context.Context, who Actor, hostID, kid string) (Host, *Error) {
	var result Host
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		if _, loadErr := s.loadHost(ctx, tx, hostID); loadErr != nil {
			return loadErr
		}
		var thumbprint string
		if err := tx.QueryRowContext(ctx, "SELECT thumbprint FROM host_keys WHERE host_id = ? AND kid = ?", hostID, kid).Scan(&thumbprint); errors.Is(err, sql.ErrNoRows) {
			return notFound("key")
		} else if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM host_keys WHERE host_id = ? AND kid = ?", hostID, kid); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE hosts SET updated_at = ? WHERE id = ?", stamp(s.now()), hostID); err != nil {
			return err
		}
		if err := s.appendAudit(ctx, tx, who, "host.key_remove", hostID, map[string]any{"kid": kid, "thumbprint": thumbprint}, outcomeOK); err != nil {
			return err
		}
		var reload *Error
		if result, reload = s.loadHost(ctx, tx, hostID); reload != nil {
			return reload
		}
		return nil
	})
	if err != nil {
		return Host{}, asError(err)
	}
	s.notifyHostsChanged()
	return result, nil
}
