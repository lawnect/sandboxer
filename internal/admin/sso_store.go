package admin

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"net/mail"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	settingSSO            = "sso"
	settingAppliedSSO     = "sso_applied"
	secretSSOClientSecret = "sso_client_secret"

	// ssoPasswordHash는 SSO로만 만든 관리자 계정의 password_hash 표시 값이다.
	// argon2id PHC 형식이 아니므로 어떤 비밀번호로도 로그인할 수 없다.
	ssoPasswordHash = "sso"

	maxSSOEntries    = 200
	maxSSOEntryBytes = 256
	maxSSOSecret     = 1024
	maxSSOLabelRunes = 32
)

// SSOSettings는 관리 콘솔의 OpenID Connect(SSO) 설정이다.
// ClientSecret은 암호화해 secrets 테이블에 따로 보관하며 JSON 응답에 싣지 않는다.
type SSOSettings struct {
	Enabled       bool     `json:"enabled"`
	Label         string   `json:"label"`
	Issuer        string   `json:"issuer"`
	ClientID      string   `json:"clientId"`
	ClientSecret  string   `json:"-"`
	Scopes        []string `json:"scopes"`
	GroupsClaim   string   `json:"groupsClaim"`
	AllowedUsers  []string `json:"allowedUsers"`
	AllowedGroups []string `json:"allowedGroups"`
	// PasswordLogin이 false이면 공개 주소에서는 SSO만 허용한다. 로컬 관리 포트(루프백)는 항상 비밀번호 로그인을 허용한다.
	PasswordLogin bool `json:"passwordLogin"`
}

// SSOInput은 콘솔에서 SSO 설정을 저장할 때 받는 입력이다. ClientSecret을 비우면 저장된 시크릿을 유지한다.
type SSOInput struct {
	Enabled           bool     `json:"enabled"`
	Label             string   `json:"label"`
	Issuer            string   `json:"issuer"`
	ClientID          string   `json:"clientId"`
	ClientSecret      string   `json:"clientSecret"`
	ClearClientSecret bool     `json:"clearClientSecret,omitempty"`
	Scopes            []string `json:"scopes"`
	GroupsClaim       string   `json:"groupsClaim"`
	AllowedUsers      []string `json:"allowedUsers"`
	AllowedGroups     []string `json:"allowedGroups"`
	PasswordLogin     bool     `json:"passwordLogin"`
}

// DefaultSSO는 기본 SSO 설정(비활성)을 돌려준다.
func DefaultSSO() SSOSettings {
	return SSOSettings{
		Scopes:        []string{"openid", "email", "profile"},
		GroupsClaim:   "groups",
		AllowedUsers:  []string{},
		AllowedGroups: []string{},
		PasswordLogin: true,
	}
}

// SecretHint는 클라이언트 시크릿의 마지막 4글자만 돌려준다(8자 미만이면 빈 문자열).
func (s SSOSettings) SecretHint() string {
	if len(s.ClientSecret) < 8 {
		return ""
	}
	return s.ClientSecret[len(s.ClientSecret)-4:]
}

func plainSSOValue(value string, limit int) bool {
	return value != "" && len(value) <= limit && strings.IndexFunc(value, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) < 0
}

func asciiOnly(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}

// validSSOEmail은 ASCII 이메일 주소인지 확인한다(대소문자 변환 시 비ASCII 충돌 방지).
func validSSOEmail(value string) bool {
	if value == "" || len(value) > maxSSOEntryBytes || !asciiOnly(value) || strings.ContainsAny(value, " \t\r\n") {
		return false
	}
	addr, err := mail.ParseAddress(value)
	if err != nil || addr.Address != value || addr.Name != "" {
		return false
	}
	local, domain, ok := strings.Cut(value, "@")
	if !ok || local == "" || domain == "" || !strings.Contains(domain, ".") {
		return false
	}
	return checkHostname("allowedUsers", strings.ToLower(domain)) == nil
}

func allowedUserEntry(entry string) bool {
	if domain, ok := strings.CutPrefix(entry, "@"); ok {
		return domain != "" && strings.Contains(domain, ".") && checkHostname("allowedUsers", domain) == nil
	}
	return validSSOEmail(entry)
}

func normalizeSSOList(entries []string, lower bool, valid func(string) bool) ([]string, bool) {
	if len(entries) > maxSSOEntries {
		return nil, false
	}
	out := make([]string, 0, len(entries))
	for _, entry := range entries {
		entry = strings.TrimSpace(entry)
		if lower {
			entry = strings.ToLower(entry)
		}
		if !valid(entry) {
			return nil, false
		}
		if !slices.Contains(out, entry) {
			out = append(out, entry)
		}
	}
	return out, true
}

// ValidIssuer는 OIDC 발급자 URL이 쿼리·프래그먼트·자격 증명 없는 https 주소인지 확인한다.
func ValidIssuer(issuer string) bool {
	u, err := url.Parse(issuer)
	return err == nil && u.Scheme == "https" && u.Host != "" && u.User == nil && u.RawQuery == "" && !u.ForceQuery && u.Fragment == "" && len(issuer) <= maxSSOEntryBytes
}

// Normalize는 SSO 설정을 정규화하고 규칙을 검사한다.
// 활성화하려면 발급자 URL, 클라이언트 ID, 그리고 허용 사용자 또는 허용 그룹이 하나 이상 있어야 한다.
// 발급자의 끝 슬래시는 OIDC 발급자 정확 일치(예: Auth0·Authentik)를 깨뜨리지 않도록 유지한다.
func (s SSOSettings) Normalize() (SSOSettings, bool) {
	s.Label = strings.TrimSpace(s.Label)
	s.Issuer = strings.TrimSpace(s.Issuer)
	s.ClientID = strings.TrimSpace(s.ClientID)
	s.GroupsClaim = strings.TrimSpace(s.GroupsClaim)
	if utf8.RuneCountInString(s.Label) > maxSSOLabelRunes || strings.IndexFunc(s.Label, unicode.IsControl) >= 0 ||
		(s.Issuer != "" && !ValidIssuer(s.Issuer)) ||
		(s.ClientID != "" && !plainSSOValue(s.ClientID, maxSSOEntryBytes)) ||
		(s.ClientSecret != "" && !plainSSOValue(s.ClientSecret, maxSSOSecret)) ||
		(s.GroupsClaim != "" && !plainSSOValue(s.GroupsClaim, 64)) {
		return s, false
	}
	var ok [3]bool
	s.Scopes, ok[0] = normalizeSSOList(s.Scopes, false, func(v string) bool { return plainSSOValue(v, 64) })
	s.AllowedUsers, ok[1] = normalizeSSOList(s.AllowedUsers, true, allowedUserEntry)
	s.AllowedGroups, ok[2] = normalizeSSOList(s.AllowedGroups, false, func(v string) bool {
		return v != "" && len(v) <= maxSSOEntryBytes && strings.IndexFunc(v, unicode.IsControl) < 0
	})
	if ok != [3]bool{true, true, true} {
		return s, false
	}
	if !slices.Contains(s.Scopes, "openid") {
		s.Scopes = append([]string{"openid"}, s.Scopes...)
	}
	if s.GroupsClaim == "" {
		s.GroupsClaim = "groups"
	}
	if s.Enabled && (s.Issuer == "" || s.ClientID == "" || len(s.AllowedUsers)+len(s.AllowedGroups) == 0) {
		return s, false
	}
	if !s.Enabled {
		s.PasswordLogin = true
	}
	return s, true
}

func unquoteEnv(s string) string {
	if len(s) >= 2 && (s[0] == '"' || s[0] == '\'') && s[len(s)-1] == s[0] {
		return s[1 : len(s)-1]
	}
	return s
}

// SSOFromEnv는 환경 변수(SANDBOXER_OIDC_*, SANDBOXER_ADMIN_EMAILS, SANDBOXER_ADMIN_GROUPS, SANDBOXER_PASSWORD_LOGIN)에서
// 관리 콘솔 SSO 설정을 읽는다. 값이 잘못돼도 서버 시작을 막지 않고 경고 목록을 돌려준다.
func SSOFromEnv(getenv func(string) string) (*SSOSettings, []string) {
	var warnings []string
	value := func(name string) string { return strings.TrimSpace(unquoteEnv(strings.TrimSpace(getenv(name)))) }
	list := func(name string) []string {
		return strings.FieldsFunc(value(name), func(r rune) bool { return r == ',' || unicode.IsSpace(r) })
	}
	// 그룹 이름에는 공백이 들어갈 수 있으므로(예: "Sandboxer Admins") 쉼표로만 나눈다.
	commaList := func(name string) []string {
		raw := value(name)
		if raw == "" {
			return nil
		}
		parts := strings.Split(raw, ",")
		out := make([]string, 0, len(parts))
		for _, part := range parts {
			if item := strings.TrimSpace(part); item != "" {
				out = append(out, item)
			}
		}
		return out
	}
	issuer := value("SANDBOXER_OIDC_ISSUER")
	if issuer == "" {
		for _, name := range []string{
			"SANDBOXER_OIDC_LABEL",
			"SANDBOXER_OIDC_CLIENT_ID",
			"SANDBOXER_OIDC_CLIENT_SECRET",
			"SANDBOXER_OIDC_SCOPES",
			"SANDBOXER_OIDC_GROUPS_CLAIM",
			"SANDBOXER_ADMIN_EMAILS",
			"SANDBOXER_ADMIN_GROUPS",
			"SANDBOXER_PASSWORD_LOGIN",
		} {
			if strings.TrimSpace(getenv(name)) != "" {
				warnings = append(warnings, name+" is ignored until SANDBOXER_OIDC_ISSUER is set")
			}
		}
		return nil, warnings
	}
	passwordLogin := true
	if raw := value("SANDBOXER_PASSWORD_LOGIN"); raw != "" {
		parsed, err := strconv.ParseBool(raw)
		if err != nil {
			warnings = append(warnings, "single sign-on from the environment is off: SANDBOXER_PASSWORD_LOGIN must be true or false")
			return nil, warnings
		}
		passwordLogin = parsed
	}
	scopes := list("SANDBOXER_OIDC_SCOPES")
	if len(scopes) == 0 {
		scopes = DefaultSSO().Scopes
	}
	sso, ok := SSOSettings{
		Enabled:       true,
		Label:         value("SANDBOXER_OIDC_LABEL"),
		Issuer:        issuer,
		ClientID:      value("SANDBOXER_OIDC_CLIENT_ID"),
		ClientSecret:  getenv("SANDBOXER_OIDC_CLIENT_SECRET"),
		Scopes:        scopes,
		GroupsClaim:   value("SANDBOXER_OIDC_GROUPS_CLAIM"),
		AllowedUsers:  list("SANDBOXER_ADMIN_EMAILS"),
		AllowedGroups: commaList("SANDBOXER_ADMIN_GROUPS"),
		PasswordLogin: passwordLogin,
	}.Normalize()
	if !ok {
		warnings = append(warnings, "single sign-on from the environment is off: it needs an https SANDBOXER_OIDC_ISSUER, SANDBOXER_OIDC_CLIENT_ID, and valid SANDBOXER_ADMIN_EMAILS (emails or @domain) or SANDBOXER_ADMIN_GROUPS")
		return nil, warnings
	}
	return &sso, warnings
}

// ssoEmailListed는 이메일 또는 "@도메인"이 AllowedUsers에 있는지 본다(목록이 비어 있으면 true).
func ssoEmailListed(settings SSOSettings, email string) bool {
	if len(settings.AllowedUsers) == 0 {
		return true
	}
	_, domain, _ := strings.Cut(email, "@")
	return slices.ContainsFunc(settings.AllowedUsers, func(entry string) bool {
		return entry == email || (strings.HasPrefix(entry, "@") && entry[1:] == domain)
	})
}

// ssoAllowed는 이메일과 그룹이 SSO 허용 목록을 만족하는지 판정한다.
// 둘 다 비어 있으면 아무도 통과하지 못하며, 둘 다 설정돼 있으면 둘 다 만족해야 한다.
func ssoAllowed(settings SSOSettings, email string, groups []string) bool {
	if len(settings.AllowedUsers) == 0 && len(settings.AllowedGroups) == 0 {
		return false
	}
	if !ssoEmailListed(settings, email) {
		return false
	}
	if len(settings.AllowedGroups) != 0 && !slices.ContainsFunc(groups, func(group string) bool { return slices.Contains(settings.AllowedGroups, group) }) {
		return false
	}
	return true
}

func (s *Store) readStoredSSO(ctx context.Context, q execer) (settings SSOSettings, source, updatedAt string, secretUnreadable bool, err error) {
	var raw string
	row := q.QueryRowContext(ctx, "SELECT value, updated_at FROM settings WHERE key = ?", settingSSO)
	switch scanErr := row.Scan(&raw, &updatedAt); {
	case errors.Is(scanErr, sql.ErrNoRows):
		return DefaultSSO(), "default", "", false, nil
	case scanErr != nil:
		return DefaultSSO(), "default", "", false, scanErr
	}
	if unmarshalErr := json.Unmarshal([]byte(raw), &settings); unmarshalErr != nil {
		return DefaultSSO(), "default", "", false, unmarshalErr
	}
	secret, found, secErr := s.getSecret(ctx, q, secretSSOClientSecret)
	if secErr != nil {
		slog.Warn("stored SSO client secret cannot be decrypted", "error", secErr)
		secretUnreadable = true
	} else if found {
		settings.ClientSecret = secret
	}
	normalized, ok := settings.Normalize()
	if !ok {
		return DefaultSSO(), "default", "", secretUnreadable, errors.New("stored SSO settings are invalid")
	}
	return normalized, "database", updatedAt, secretUnreadable, nil
}

// SSO는 적용 중인 SSO 설정과 출처("environment"|"database"|"default"), 수정 시각, 시크릿 복호화 실패 여부를 돌려준다.
// 환경 변수로 구성한 SSO는 콘솔 저장값보다 우선한다.
func (s *Store) SSO(ctx context.Context) (settings SSOSettings, source, updatedAt string, secretUnreadable bool, err error) {
	if s.envSSO != nil {
		return *s.envSSO, "environment", "", false, nil
	}
	return s.readStoredSSO(ctx, s.db)
}

// ssoRevoked는 SSO 설정 변경으로 종료된 세션 수와 사유다.
type ssoRevoked struct {
	sessions int
	reasons  []string
}

func ssoPolicyEqual(a, b SSOSettings) bool {
	return a.Enabled == b.Enabled &&
		a.Issuer == b.Issuer &&
		a.ClientID == b.ClientID &&
		a.GroupsClaim == b.GroupsClaim &&
		slices.Equal(slices.Sorted(slices.Values(a.AllowedUsers)), slices.Sorted(slices.Values(b.AllowedUsers))) &&
		slices.Equal(slices.Sorted(slices.Values(a.AllowedGroups)), slices.Sorted(slices.Values(b.AllowedGroups)))
}

// reconcileStartupSSO는 서버 시작 시 현재 유효한 SSO 설정(환경 변수 포함)을 직전 적용본과 비교해
// 더 이상 허용되지 않는 SSO 관리자의 활성 세션을 정리한다.
func (s *Store) reconcileStartupSSO(ctx context.Context) error {
	after, _, _, _, err := s.SSO(ctx)
	if err != nil {
		// 손상된 DB 행으로 서버 부팅 자체가 막히지 않게 경고만 남기고 건너뛴다(요청 시 fail-closed).
		slog.Warn("could not read SSO settings during startup reconciliation", "error", err)
		return nil
	}
	return s.inTx(ctx, func(tx *sql.Tx) error {
		rawBefore, found, err := s.getSetting(ctx, tx, settingAppliedSSO)
		if err != nil {
			return err
		}
		var before SSOSettings
		if found {
			if err := json.Unmarshal([]byte(rawBefore), &before); err != nil {
				found = false
			}
		}
		if found && ssoPolicyEqual(before, after) {
			return nil
		}
		if found {
			revoked, err := s.revokeDisplacedSSOSessions(ctx, tx, "", before, after)
			if err != nil {
				return err
			}
			if revoked.sessions > 0 {
				slog.Info("revoked displaced SSO sessions on startup", "sessions", revoked.sessions, "reasons", revoked.reasons)
			}
		} else if after.Enabled {
			// 이전 스냅샷이 없어도 현재 정책에 맞지 않는 기존 SSO 세션을 정리한다.
			if _, err := s.revokeDisplacedSSOSessions(ctx, tx, "", after, after); err != nil {
				return err
			}
		}
		if !after.Enabled && !found {
			return nil
		}
		encoded, err := json.Marshal(after)
		if err != nil {
			return err
		}
		return s.putSetting(ctx, tx, settingAppliedSSO, string(encoded))
	})
}

// revokeDisplacedSSOSessions는 설정 변경으로 더 이상 허용되지 않는 SSO 연결 관리자의 세션을 즉시 끝낸다.
// 설정을 바꾼 본인의 현재 세션(keepTokenHash)만 유지해 오타를 고칠 수 있게 한다.
func (s *Store) revokeDisplacedSSOSessions(ctx context.Context, tx *sql.Tx, keepTokenHash string, before, after SSOSettings) (ssoRevoked, error) {
	var reasons []string
	if before.Issuer != after.Issuer || before.ClientID != after.ClientID || before.GroupsClaim != after.GroupsClaim {
		reasons = append(reasons, "provider_changed")
	}
	if before.Enabled && !after.Enabled {
		reasons = append(reasons, "sso_disabled")
	}
	if !slices.Equal(slices.Sorted(slices.Values(before.AllowedGroups)), slices.Sorted(slices.Values(after.AllowedGroups))) {
		reasons = append(reasons, "allowed_groups_changed")
	}
	rows, err := tx.QueryContext(ctx, "SELECT id, name, sso_issuer FROM admins WHERE sso_issuer != '' AND sso_subject != ''")
	if err != nil {
		return ssoRevoked{}, err
	}
	var ids []string
	issuerMismatch := false
	for rows.Next() {
		var id, name, ssoIssuer string
		if err := rows.Scan(&id, &name, &ssoIssuer); err != nil {
			rows.Close()
			return ssoRevoked{}, err
		}
		wrongIssuer := after.Enabled && ssoIssuer != after.Issuer
		if wrongIssuer {
			issuerMismatch = true
		}
		if len(reasons) > 0 || !after.Enabled || wrongIssuer || !ssoEmailListed(after, strings.ToLower(name)) {
			ids = append(ids, id)
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return ssoRevoked{}, err
	}
	rows.Close()
	if len(ids) == 0 {
		return ssoRevoked{}, nil
	}
	if len(reasons) == 0 {
		if issuerMismatch {
			reasons = []string{"provider_changed"}
		} else {
			reasons = []string{"not_allowed"}
		}
	}
	total := 0
	for _, id := range ids {
		var res sql.Result
		if keepTokenHash != "" {
			res, err = tx.ExecContext(ctx, "DELETE FROM sessions WHERE admin_id = ? AND token_hash != ?", id, keepTokenHash)
		} else {
			res, err = tx.ExecContext(ctx, "DELETE FROM sessions WHERE admin_id = ?", id)
		}
		if err != nil {
			return ssoRevoked{}, err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			total += int(n)
		}
	}
	return ssoRevoked{sessions: total, reasons: reasons}, nil
}

// UpdateSSO는 콘솔에서 SSO 설정을 저장하고, 영향을 받는 SSO 세션을 끝낸 뒤 감사 로그를 남긴다.
func (s *Store) UpdateSSO(ctx context.Context, who Actor, keepTokenHash string, in SSOInput) (SSOSettings, string, bool, *Error) {
	if s.envSSO != nil {
		return SSOSettings{}, "", false, conflict("sso_from_environment", "single sign-on is managed by environment variables")
	}
	var saved SSOSettings
	var updatedAt string
	var secretUnreadable bool
	var failure *Error
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		before, _, _, priorUnreadable, readErr := s.readStoredSSO(ctx, tx)
		if readErr != nil {
			before = DefaultSSO()
		}
		secret := strings.TrimSpace(in.ClientSecret)
		secretChanged := false
		switch {
		case in.ClearClientSecret:
			had, err := s.hasSecret(ctx, tx, secretSSOClientSecret)
			if err != nil {
				return err
			}
			secretChanged = had
			secret = ""
			secretUnreadable = false
		case secret != "":
			secretChanged = true
			secretUnreadable = false
		default:
			secret = before.ClientSecret
			secretUnreadable = priorUnreadable
		}
		candidate := SSOSettings{
			Enabled:       in.Enabled,
			Label:         in.Label,
			Issuer:        in.Issuer,
			ClientID:      in.ClientID,
			ClientSecret:  secret,
			Scopes:        in.Scopes,
			GroupsClaim:   in.GroupsClaim,
			AllowedUsers:  in.AllowedUsers,
			AllowedGroups: in.AllowedGroups,
			PasswordLogin: in.PasswordLogin,
		}
		var ok bool
		saved, ok = candidate.Normalize()
		if !ok {
			failure = invalid("sso", "invalid_sso", "turning SSO on requires an https issuer URL, a client ID, and at least one allowed user or group")
			return nil
		}
		raw, err := json.Marshal(saved)
		if err != nil {
			return err
		}
		updatedAt = stamp(s.now())
		if err := s.putSettingAt(ctx, tx, settingSSO, string(raw), updatedAt); err != nil {
			return err
		}
		if err := s.putSettingAt(ctx, tx, settingAppliedSSO, string(raw), updatedAt); err != nil {
			return err
		}
		if in.ClearClientSecret {
			if err := s.deleteSecret(ctx, tx, secretSSOClientSecret); err != nil {
				return err
			}
		} else if secretChanged {
			if err := s.putSecret(ctx, tx, secretSSOClientSecret, saved.ClientSecret); err != nil {
				return err
			}
		}
		revoked, err := s.revokeDisplacedSSOSessions(ctx, tx, keepTokenHash, before, saved)
		if err != nil {
			return err
		}
		detail := map[string]any{
			"enabled":       saved.Enabled,
			"issuer":        saved.Issuer,
			"clientId":      saved.ClientID,
			"secretChanged": secretChanged,
			"allowedUsers":  saved.AllowedUsers,
			"allowedGroups": saved.AllowedGroups,
			"passwordLogin": saved.PasswordLogin,
		}
		if revoked.sessions > 0 {
			detail["sessionsRevoked"] = revoked.sessions
			detail["sessionsRevokedFor"] = revoked.reasons
		}
		return s.appendAudit(ctx, tx, who, "admin.sso_update", "sso", detail, outcomeOK)
	})
	if err != nil {
		return SSOSettings{}, "", false, internal(err)
	}
	if failure != nil {
		return SSOSettings{}, "", false, failure
	}
	return saved, updatedAt, secretUnreadable, nil
}

// ResetSSO는 콘솔에 저장한 SSO 설정과 시크릿을 초기화한다.
func (s *Store) ResetSSO(ctx context.Context, who Actor, keepTokenHash string) (SSOSettings, *Error) {
	if s.envSSO != nil {
		return SSOSettings{}, conflict("sso_from_environment", "single sign-on is managed by environment variables")
	}
	after := DefaultSSO()
	encodedAfter, err := json.Marshal(after)
	if err != nil {
		return SSOSettings{}, internal(err)
	}
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		before, _, _, _, readErr := s.readStoredSSO(ctx, tx)
		if readErr != nil {
			before = DefaultSSO()
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM settings WHERE key = ?", settingSSO); err != nil {
			return err
		}
		if err := s.putSetting(ctx, tx, settingAppliedSSO, string(encodedAfter)); err != nil {
			return err
		}
		if err := s.deleteSecret(ctx, tx, secretSSOClientSecret); err != nil {
			return err
		}
		revoked, err := s.revokeDisplacedSSOSessions(ctx, tx, keepTokenHash, before, after)
		if err != nil {
			return err
		}
		detail := map[string]any{}
		if revoked.sessions > 0 {
			detail["sessionsRevoked"] = revoked.sessions
			detail["sessionsRevokedFor"] = revoked.reasons
		}
		return s.appendAudit(ctx, tx, who, "admin.sso_reset", "sso", detail, outcomeOK)
	})
	if err != nil {
		return SSOSettings{}, internal(err)
	}
	return after, nil
}

// errSSOIdentityMismatch는 같은 발급자의 다른 주체(sub)에 이미 연결된 이메일로 로그인할 때 돌려준다.
var errSSOIdentityMismatch = errors.New("administrator is bound to another single sign-on account")

// SSOAdminLogin은 검증된 OIDC 신원(issuer, subject, email)으로 관리자를 찾거나 만들고 세션을 연다.
func (s *Store) SSOAdminLogin(ctx context.Context, issuer, subject, email, idToken string, who Actor) (Session, error) {
	if !validSSOEmail(email) || issuer == "" || subject == "" {
		return Session{}, errors.New("invalid SSO identity")
	}
	now := s.now()
	token, err := newToken(32)
	if err != nil {
		return Session{}, err
	}
	csrf, err := newToken(24)
	if err != nil {
		return Session{}, err
	}
	var session Session
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		var admin Admin
		var passwordHash string
		var createdAt string
		qErr := tx.QueryRowContext(ctx,
			"SELECT id, name, password_hash, created_at FROM admins WHERE sso_issuer = ? AND sso_subject = ?",
			issuer, subject,
		).Scan(&admin.ID, &admin.Name, &passwordHash, &createdAt)
		switch {
		case qErr == nil:
			admin.CreatedAt = createdAt
			admin.SSOOnly = passwordHash == ssoPasswordHash
			admin.SSOBound = true
			// 공급자에서 이메일이 바뀌었을 때, SSO 전용 계정은 검증된 새 이메일로 이름을 따라간다.
			if nameKey(admin.Name) != nameKey(email) && admin.SSOOnly {
				res, err := tx.ExecContext(ctx,
					`UPDATE admins SET name = ?, name_key = ? WHERE id = ? AND password_hash = ? AND NOT EXISTS (SELECT 1 FROM admins WHERE name_key = ? AND id != ?)`,
					email, nameKey(email), admin.ID, ssoPasswordHash, nameKey(email), admin.ID,
				)
				if err != nil {
					return err
				}
				if changed, _ := res.RowsAffected(); changed == 1 {
					admin.Name = email
				}
			}
		case errors.Is(qErr, sql.ErrNoRows):
			var boundIssuer, boundSubject string
			eErr := tx.QueryRowContext(ctx,
				"SELECT id, name, password_hash, created_at, sso_issuer, sso_subject FROM admins WHERE name_key = ?",
				nameKey(email),
			).Scan(&admin.ID, &admin.Name, &passwordHash, &createdAt, &boundIssuer, &boundSubject)
			switch {
			case eErr == nil && boundIssuer == issuer && boundSubject != "":
				// 같은 공급자의 다른 계정이 같은 이메일을 주장해도 기존 계정을 탈취할 수 없다.
				return errSSOIdentityMismatch
			case eErr == nil:
				admin.CreatedAt = createdAt
				admin.SSOOnly = passwordHash == ssoPasswordHash
				admin.SSOBound = true
				if _, err := tx.ExecContext(ctx, "UPDATE admins SET sso_issuer = ?, sso_subject = ? WHERE id = ?", issuer, subject, admin.ID); err != nil {
					return err
				}
			case errors.Is(eErr, sql.ErrNoRows):
				id, err := newID()
				if err != nil {
					return err
				}
				admin = Admin{ID: id, Name: email, CreatedAt: stamp(now), SSOOnly: true, SSOBound: true}
				if _, err := tx.ExecContext(ctx,
					`INSERT INTO admins(id, name, name_key, password_hash, created_at, sso_issuer, sso_subject) VALUES (?, ?, ?, ?, ?, ?, ?)`,
					id, email, nameKey(email), ssoPasswordHash, admin.CreatedAt, issuer, subject,
				); err != nil {
					return err
				}
			default:
				return eErr
			}
		default:
			return qErr
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM sessions WHERE expires_at <= ? OR last_seen_at <= ?", stamp(now), stamp(now.Add(-s.idle))); err != nil {
			return err
		}
		expiresAt := now.Add(s.life)
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO sessions(token_hash, admin_id, csrf_token, created_at, last_seen_at, expires_at, sso_id_token, sso_issuer) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			hashToken(token), admin.ID, csrf, stamp(now), stamp(now), stamp(expiresAt), idToken, issuer,
		); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE admins SET last_login_at = ? WHERE id = ?", stamp(now), admin.ID); err != nil {
			return err
		}
		admin.LastLoginAt = stamp(now)
		session = Session{Token: token, CSRF: csrf, Admin: admin, ExpiresAt: expiresAt}
		return s.appendAudit(ctx, tx, who.forAdmin(admin), "session.login", admin.Name, map[string]any{"method": "sso"}, outcomeOK)
	})
	if err != nil {
		return Session{}, err
	}
	return session, nil
}

// RecordSSOFailure는 실패한 SSO 로그인 시도를 속도 제한과 감사 로그에 남긴다.
func (s *Store) RecordSSOFailure(ctx context.Context, ip, email, reason string) {
	s.failures.fail("ip:"+rateLimitIP(ip), s.now())
	name := "(unknown)"
	if validSSOEmail(email) {
		name = email
	}
	if err := s.appendAudit(ctx, s.db, Actor{IP: ip, Name: name}, "session.login_failed", name, map[string]any{"method": "sso", "reason": reason}, outcomeFailed); err != nil {
		slog.Error("could not record a failed SSO sign-in", "error", err)
	}
}

// hasEnvSSO는 환경 변수로 SSO가 설정됐는지 돌려준다.
func (s *Store) hasEnvSSO() bool { return s.envSSO != nil }
