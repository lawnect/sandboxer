package admin

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base32"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// SetupCodeFile은 첫 관리자를 만들 일회용 코드가 든 파일 이름이다(데이터 폴더 안, 0600).
const SetupCodeFile = "setup-code"

const settingSetupCodeHash = "setup_code_hash"

// Admin은 관리자 계정이다. 암호 해시는 밖으로 나가지 않는다.
type Admin struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	CreatedAt   string `json:"createdAt"`
	LastLoginAt string `json:"lastLoginAt,omitempty"`
	SSOOnly     bool   `json:"ssoOnly,omitempty"`
	SSOBound    bool   `json:"ssoBound,omitempty"`
}

// Principal은 요청을 보낸 로그인된 관리자와 그 세션이다.
type Principal struct {
	Admin      Admin
	CSRF       string
	TokenHash  string
	SSOIDToken string
	SSOIssuer  string
}

// Session은 로그인 직후 한 번만 만들어지는 값이다. Token은 쿠키로만 나간다.
type Session struct {
	Token     string
	CSRF      string
	Admin     Admin
	ExpiresAt time.Time
}

func newToken(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

func hashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func newID() (string, error) {
	token, err := newToken(12)
	return "a_" + strings.NewReplacer("-", "x", "_", "y").Replace(token), err
}

func nameKey(name string) string { return strings.ToLower(name) }

func (a Actor) forAdmin(admin Admin) Actor { return Actor{ID: admin.ID, Name: admin.Name, IP: a.IP} }

// SetupRequired는 관리자가 한 명도 없는지 본다.
func (s *Store) SetupRequired(ctx context.Context) (bool, error) {
	var count int
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM admins").Scan(&count); err != nil {
		return false, err
	}
	return count == 0, nil
}

// PrepareSetupCode는 서버가 뜰 때 부른다. 관리자가 없으면 새 일회용 코드를 만들어 파일에 쓰고 파일 경로를 돌려준다.
// 코드는 저장소에 해시로만 남고, 서버를 다시 띄우면 이전 코드는 무효가 된다. 관리자가 있으면 남은 코드와 파일을 지운다.
func (s *Store) PrepareSetupCode(ctx context.Context) (path string, err error) {
	path = filepath.Join(s.dir, SetupCodeFile)
	required, err := s.SetupRequired(ctx)
	if err != nil {
		return "", err
	}
	if !required {
		if err := s.inTx(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, "DELETE FROM settings WHERE key = ?", settingSetupCodeHash)
			return err
		}); err != nil {
			return "", err
		}
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			slog.Warn("could not remove a stale setup code file", "path", path, "error", err)
		}
		return "", nil
	}
	raw := make([]byte, 15)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	plain := base32.StdEncoding.EncodeToString(raw) // 24자, 패딩 없음
	temp, err := os.CreateTemp(s.dir, ".setup-code-*")
	if err != nil {
		return "", fmt.Errorf("write setup code: %w", err)
	}
	defer os.Remove(temp.Name())
	// CreateTemp는 0600으로 만든다. 코드가 보이기 전에 권한이 정해진다.
	if _, err := temp.WriteString(formatSetupCode(plain) + "\n"); err != nil {
		temp.Close()
		return "", fmt.Errorf("write setup code: %w", err)
	}
	if err := temp.Close(); err != nil {
		return "", err
	}
	if err := s.inTx(ctx, func(tx *sql.Tx) error {
		return s.putSetting(ctx, tx, settingSetupCodeHash, hashToken(plain))
	}); err != nil {
		return "", err
	}
	if err := os.Rename(temp.Name(), path); err != nil {
		return "", fmt.Errorf("write setup code: %w", err)
	}
	return path, nil
}

func formatSetupCode(plain string) string {
	var groups []string
	for len(plain) > 4 {
		groups = append(groups, plain[:4])
		plain = plain[4:]
	}
	return strings.Join(append(groups, plain), "-")
}

// normalizeSetupCode는 사람이 붙여 넣은 코드에서 하이픈·공백을 걷고 대문자로 맞춘다.
func normalizeSetupCode(code string) string {
	return strings.ToUpper(strings.NewReplacer("-", "", " ", "", "\t", "", "\n", "", "\r", "").Replace(code))
}

// Setup은 설정 코드로 첫 관리자를 만든다. 만든 뒤 코드는 무효이고 파일은 지워진다.
func (s *Store) Setup(ctx context.Context, code, name, password string, who Actor) (Admin, *Error) {
	now := s.now()
	key := "setup:" + rateLimitIP(who.IP)
	if blocked, wait := s.failures.blocked(key, ipLimit, now); blocked {
		return Admin{}, tooManyAttempts(wait)
	}
	failCode := func(reason string, cause error) (Admin, *Error) {
		s.failures.fail(key, now)
		return Admin{}, &Error{Status: http.StatusForbidden, Code: "invalid_setup_code", Reason: reason, Message: "the setup code is not valid", Cause: cause}
	}
	var admin Admin
	var failure *Error
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		var count int
		if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM admins").Scan(&count); err != nil {
			return err
		}
		if count != 0 {
			failure = conflict("setup_done", "an administrator already exists")
			return nil
		}
		stored, found, err := s.getSetting(ctx, tx, settingSetupCodeHash)
		if err != nil {
			return err
		}
		if !found {
			_, failure = failCode("no_code_issued", errors.New("no setup code is active; restart the server to issue one"))
			return nil
		}
		if subtle.ConstantTimeCompare([]byte(hashToken(normalizeSetupCode(code))), []byte(stored)) != 1 {
			_, failure = failCode("wrong_code", errors.New("setup code did not match"))
			return nil
		}
		if failure = checkName("name", name); failure != nil {
			return nil
		}
		if failure = checkPassword("password", password, name); failure != nil {
			return nil
		}
		hash, err := hashPasswordCtx(ctx, password, s.passwd)
		if err != nil {
			return err
		}
		id, err := newID()
		if err != nil {
			return err
		}
		admin = Admin{ID: id, Name: name, CreatedAt: stamp(now)}
		if _, err := tx.ExecContext(ctx, `INSERT INTO admins(id, name, name_key, password_hash, created_at) VALUES (?, ?, ?, ?, ?)`,
			id, name, nameKey(name), hash, admin.CreatedAt); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM settings WHERE key = ?", settingSetupCodeHash); err != nil {
			return err
		}
		return s.appendAudit(ctx, tx, who.forAdmin(admin), "setup.admin_create", name, nil, outcomeOK)
	})
	if err != nil {
		return Admin{}, internal(err)
	}
	if failure != nil {
		return Admin{}, failure
	}
	s.failures.reset(key)
	if err := os.Remove(filepath.Join(s.dir, SetupCodeFile)); err != nil && !errors.Is(err, os.ErrNotExist) {
		slog.Warn("setup code was used but its file could not be removed", "error", err)
	}
	return admin, nil
}

func tooManyAttempts(wait time.Duration) *Error {
	seconds := int(wait/time.Second) + 1
	return &Error{Status: http.StatusTooManyRequests, Code: "rate_limited", Message: "too many attempts; try again later", RetryAfter: seconds}
}

// Login은 이름과 암호를 확인하고 세션을 만든다. 이름이 없든 암호가 틀리든 같은 응답과 비슷한 시간이 걸린다.
func (s *Store) Login(ctx context.Context, name, password string, who Actor) (Session, *Error) {
	now := s.now()
	ipKey := "ip:" + rateLimitIP(who.IP)
	if blocked, wait := s.failures.blocked(ipKey, ipLimit, now); blocked {
		return Session{}, tooManyAttempts(wait)
	}
	if len(name) > maxLoginNameBytes || len(password) > maxPasswordBytes {
		s.failures.fail(ipKey, now)
		return Session{}, &Error{Status: http.StatusUnauthorized, Code: "invalid_credentials", Message: "name or password is wrong", Reason: "oversized_input", Cause: fmt.Errorf("sign-in refused (oversized_input) from %s", who.IP)}
	}
	nameKeyed := "name:" + hashToken(nameKey(name))
	if blocked, wait := s.failures.blocked(nameKeyed, nameLimit, now); blocked {
		return Session{}, tooManyAttempts(wait)
	}
	var admin Admin
	var hash, ssoIssuer string
	row := s.db.QueryRowContext(ctx, "SELECT id, name, password_hash, created_at, sso_issuer FROM admins WHERE name_key = ?", nameKey(name))
	err := row.Scan(&admin.ID, &admin.Name, &hash, &admin.CreatedAt, &ssoIssuer)
	known := err == nil
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return Session{}, internal(err)
	}
	admin.SSOBound = ssoIssuer != ""
	ssoOnly := known && hash == ssoPasswordHash
	if !known || ssoOnly {
		hash = s.dummyHash()
	}
	ok, verifyErr := verifyPasswordCtx(ctx, password, hash)
	if verifyErr != nil {
		if errors.Is(verifyErr, context.Canceled) || errors.Is(verifyErr, context.DeadlineExceeded) {
			return Session{}, internal(verifyErr)
		}
		slog.Error("stored password hash cannot be verified", "admin", admin.ID, "error", verifyErr)
	}
	if !known || ssoOnly || !ok {
		s.failures.fail(ipKey, now)
		s.failures.fail(nameKeyed, now)
		reason := "wrong_password"
		attempt := Actor{IP: who.IP, Name: "(unknown)"}
		if known {
			attempt = Actor{ID: admin.ID, Name: admin.Name, IP: who.IP}
		} else {
			reason = "unknown_name"
		}
		// 없는 이름은 기록하지 않는다: 이름 칸에 잘못 쳐 넣은 암호가 기록에 남지 않게 한다.
		if err := s.appendAudit(ctx, s.db, attempt, "session.login_failed", attempt.Name, map[string]any{"known": known}, outcomeFailed); err != nil {
			slog.Error("could not record a failed sign-in", "error", err)
		}
		return Session{}, &Error{Status: http.StatusUnauthorized, Code: "invalid_credentials", Message: "name or password is wrong", Reason: reason, Cause: fmt.Errorf("sign-in refused (%s) for %s from %s", reason, attempt.Name, who.IP)}
	}
	token, err := newToken(32)
	if err != nil {
		return Session{}, internal(err)
	}
	csrf, err := newToken(24)
	if err != nil {
		return Session{}, internal(err)
	}
	session := Session{Token: token, CSRF: csrf, Admin: admin, ExpiresAt: now.Add(s.life)}
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		// 쓸모없어진 세션은 로그인할 때 함께 치운다.
		if _, err := tx.ExecContext(ctx, "DELETE FROM sessions WHERE expires_at <= ? OR last_seen_at <= ?", stamp(now), stamp(now.Add(-s.idle))); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO sessions(token_hash, admin_id, csrf_token, created_at, last_seen_at, expires_at) VALUES (?, ?, ?, ?, ?, ?)`,
			hashToken(token), admin.ID, csrf, stamp(now), stamp(now), stamp(session.ExpiresAt)); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE admins SET last_login_at = ? WHERE id = ?", stamp(now), admin.ID); err != nil {
			return err
		}
		return s.appendAudit(ctx, tx, who.forAdmin(admin), "session.login", admin.Name, nil, outcomeOK)
	})
	if err != nil {
		return Session{}, internal(err)
	}
	s.failures.reset(nameKeyed)
	admin.LastLoginAt = stamp(now)
	session.Admin = admin
	return session, nil
}

// Authenticate는 쿠키의 토큰으로 세션을 찾는다. 만료되었거나 오래 쓰지 않은 세션은 지우고 거절한다.
func (s *Store) Authenticate(ctx context.Context, token string) (*Principal, *Error) {
	if token == "" || len(token) > 256 {
		return nil, errUnauthenticated
	}
	hash := hashToken(token)
	var p Principal
	var lastSeen, expires, passwordHash, ssoIssuer string
	var lastLogin sql.NullString
	err := s.db.QueryRowContext(ctx, `SELECT s.csrf_token, s.last_seen_at, s.expires_at, s.sso_id_token, s.sso_issuer, a.id, a.name, a.created_at, a.last_login_at, a.password_hash, a.sso_issuer
		FROM sessions s JOIN admins a ON a.id = s.admin_id WHERE s.token_hash = ?`, hash).
		Scan(&p.CSRF, &lastSeen, &expires, &p.SSOIDToken, &p.SSOIssuer, &p.Admin.ID, &p.Admin.Name, &p.Admin.CreatedAt, &lastLogin, &passwordHash, &ssoIssuer)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, withCause(errUnauthenticated, errors.New("session not found"))
	}
	if err != nil {
		return nil, internal(err)
	}
	p.Admin.SSOOnly = passwordHash == ssoPasswordHash
	p.Admin.SSOBound = ssoIssuer != ""
	now := s.now()
	switch {
	case !parseStamp(expires).After(now):
		s.dropSession(ctx, hash)
		return nil, withCause(errUnauthenticated, errors.New("session expired"))
	case !parseStamp(lastSeen).Add(s.idle).After(now):
		s.dropSession(ctx, hash)
		return nil, withCause(errUnauthenticated, errors.New("session idle too long"))
	}
	if lastLogin.Valid {
		p.Admin.LastLoginAt = lastLogin.String
	}
	p.TokenHash = hash
	// 사용 시각은 1분에 한 번만 고쳐 요청마다 쓰기가 생기지 않게 한다.
	if now.Sub(parseStamp(lastSeen)) > time.Minute {
		if _, err := s.db.ExecContext(ctx, "UPDATE sessions SET last_seen_at = ? WHERE token_hash = ?", stamp(now), hash); err != nil {
			slog.Warn("could not refresh the session's last use", "error", err)
		}
	}
	return &p, nil
}

func withCause(e *Error, cause error) *Error {
	c := *e
	c.Cause = cause
	return &c
}

func (s *Store) dropSession(ctx context.Context, hash string) {
	if _, err := s.db.ExecContext(ctx, "DELETE FROM sessions WHERE token_hash = ?", hash); err != nil {
		slog.Warn("could not delete a dead session", "error", err)
	}
}

// Logout은 세션을 지우고 기록한다.
func (s *Store) Logout(ctx context.Context, p *Principal, ip string) *Error {
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "DELETE FROM sessions WHERE token_hash = ?", p.TokenHash); err != nil {
			return err
		}
		return s.appendAudit(ctx, tx, Actor{ID: p.Admin.ID, Name: p.Admin.Name, IP: ip}, "session.logout", p.Admin.Name, nil, outcomeOK)
	})
	if err != nil {
		return internal(err)
	}
	return nil
}

// ListAdmins는 모든 관리자를 이름순으로 돌려준다.
func (s *Store) ListAdmins(ctx context.Context) ([]Admin, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT id, name, created_at, last_login_at, password_hash, sso_issuer FROM admins ORDER BY name_key")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	admins := []Admin{}
	for rows.Next() {
		var a Admin
		var last sql.NullString
		var passwordHash, ssoIssuer string
		if err := rows.Scan(&a.ID, &a.Name, &a.CreatedAt, &last, &passwordHash, &ssoIssuer); err != nil {
			return nil, err
		}
		a.LastLoginAt = last.String
		a.SSOOnly = passwordHash == ssoPasswordHash
		a.SSOBound = ssoIssuer != ""
		admins = append(admins, a)
	}
	return admins, rows.Err()
}

// CreateAdmin은 관리자를 더한다.
func (s *Store) CreateAdmin(ctx context.Context, who Actor, name, password string) (Admin, *Error) {
	if e := checkName("name", name); e != nil {
		return Admin{}, e
	}
	if e := checkPassword("password", password, name); e != nil {
		return Admin{}, e
	}
	hash, err := hashPasswordCtx(ctx, password, s.passwd)
	if err != nil {
		return Admin{}, internal(err)
	}
	id, err := newID()
	if err != nil {
		return Admin{}, internal(err)
	}
	admin := Admin{ID: id, Name: name, CreatedAt: stamp(s.now())}
	var failure *Error
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		var taken int
		if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM admins WHERE name_key = ?", nameKey(name)).Scan(&taken); err != nil {
			return err
		}
		if taken > 0 {
			failure = conflict("name_taken", "an administrator with this name already exists")
			return nil
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO admins(id, name, name_key, password_hash, created_at) VALUES (?, ?, ?, ?, ?)`,
			id, name, nameKey(name), hash, admin.CreatedAt); err != nil {
			return err
		}
		return s.appendAudit(ctx, tx, who, "admin.create", name, nil, outcomeOK)
	})
	if err != nil {
		return Admin{}, internal(err)
	}
	if failure != nil {
		return Admin{}, failure
	}
	return admin, nil
}

// DeleteAdmin은 관리자를 지운다. 자기 자신과 마지막 관리자(또는 마지막 비밀번호 관리자)는 지울 수 없다. 세션은 함께 사라진다.
func (s *Store) DeleteAdmin(ctx context.Context, who Actor, id string) *Error {
	var failure *Error
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		var name, passwordHash string
		if err := tx.QueryRowContext(ctx, "SELECT name, password_hash FROM admins WHERE id = ?", id).Scan(&name, &passwordHash); errors.Is(err, sql.ErrNoRows) {
			failure = notFound("administrator")
			return nil
		} else if err != nil {
			return err
		}
		if id == who.ID {
			failure = conflict("self_delete", "you cannot delete your own account")
			return nil
		}
		var count int
		if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM admins").Scan(&count); err != nil {
			return err
		}
		if count <= 1 {
			failure = conflict("last_admin", "the last administrator cannot be deleted")
			return nil
		}
		if passwordHash != ssoPasswordHash {
			var pwCount int
			if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM admins WHERE password_hash != ?", ssoPasswordHash).Scan(&pwCount); err != nil {
				return err
			}
			if pwCount <= 1 {
				failure = conflict("last_password_admin", "the last administrator with a password cannot be deleted")
				return nil
			}
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM admins WHERE id = ?", id); err != nil {
			return err
		}
		return s.appendAudit(ctx, tx, who, "admin.delete", name, nil, outcomeOK)
	})
	if err != nil {
		return internal(err)
	}
	return failure
}

// ChangePassword는 암호를 바꾼다. 자기 암호는 현재 암호를 확인하고, 다른 관리자의 암호는 확인 없이 바꾼다.
// 바꾼 관리자의 다른 세션은 모두 끝난다(자기 암호를 바꿀 때 지금 세션은 남는다).
func (s *Store) ChangePassword(ctx context.Context, p *Principal, ip, targetID, current, next string) *Error {
	self := targetID == p.Admin.ID
	key := "pw:" + p.Admin.ID
	now := s.now()
	if self {
		if blocked, wait := s.failures.blocked(key, ipLimit, now); blocked {
			return tooManyAttempts(wait)
		}
		if len(current) > maxPasswordBytes {
			s.failures.fail(key, now)
			return &Error{Status: http.StatusUnprocessableEntity, Code: "invalid_value", Reason: "current_password_wrong", Field: "currentPassword", Message: "the current password is wrong"}
		}
	}
	var failure *Error
	var targetName string
	var hash string
	err := s.db.QueryRowContext(ctx, "SELECT name, password_hash FROM admins WHERE id = ?", targetID).Scan(&targetName, &hash)
	if errors.Is(err, sql.ErrNoRows) {
		return notFound("administrator")
	}
	if err != nil {
		return internal(err)
	}
	if hash == ssoPasswordHash {
		return conflict("sso_account", "this administrator signs in with SSO only")
	}
	if self {
		ok, verifyErr := verifyPasswordCtx(ctx, current, hash)
		if verifyErr != nil {
			return internal(verifyErr)
		}
		if !ok {
			s.failures.fail(key, now)
			return &Error{Status: http.StatusUnprocessableEntity, Code: "invalid_value", Reason: "current_password_wrong", Field: "currentPassword", Message: "the current password is wrong"}
		}
	}
	if e := checkPassword("newPassword", next, targetName); e != nil {
		return e
	}
	newHash, err := hashPasswordCtx(ctx, next, s.passwd)
	if err != nil {
		return internal(err)
	}
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		// 읽은 뒤 다른 요청이 암호를 바꾸거나 계정을 지웠을 수 있으므로 조건부로 갱신한다.
		res, err := tx.ExecContext(ctx, "UPDATE admins SET password_hash = ? WHERE id = ? AND password_hash = ?", newHash, targetID, hash)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			var exists int
			if qErr := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM admins WHERE id = ?", targetID).Scan(&exists); qErr != nil {
				return qErr
			}
			if exists == 0 {
				failure = notFound("administrator")
			} else {
				failure = conflict("password_changed", "the password was changed concurrently; try again")
			}
			return nil
		}
		keep := ""
		if self {
			keep = p.TokenHash
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM sessions WHERE admin_id = ? AND token_hash != ?", targetID, keep); err != nil {
			return err
		}
		return s.appendAudit(ctx, tx, Actor{ID: p.Admin.ID, Name: p.Admin.Name, IP: ip}, "admin.password_change", targetName, map[string]any{"self": self}, outcomeOK)
	})
	if err != nil {
		failure = internal(err)
	}
	if failure == nil && self {
		s.failures.reset(key)
	}
	return failure
}

// dummyHash는 없는 이름으로 로그인할 때 대신 검증할 해시다. 없는 이름도 맞는 이름만큼 걸리게 한다.
func (s *Store) dummyHash() string {
	s.dummyOnce.Do(func() {
		hash, err := hashPassword("not a real password", s.passwd)
		if err != nil {
			slog.Error("could not prepare the decoy password hash", "error", err)
		}
		s.dummy = hash
	})
	return s.dummy
}
