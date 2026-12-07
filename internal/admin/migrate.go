package admin

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
)

// migration은 스키마 한 판이다. 판 번호는 목록 위치(1부터)이며 PRAGMA user_version에 기록한다.
type migration struct {
	name string
	sql  []string
}

// migrations는 앞에서부터 차례로 적용한다. 이미 배포된 판은 고치지 않고 새 판을 뒤에 더한다.
var migrations = []migration{
	{name: "administrators, sessions, change log, settings, secrets", sql: []string{
		`CREATE TABLE admins (
			id            TEXT PRIMARY KEY,
			name          TEXT NOT NULL,
			name_key      TEXT NOT NULL UNIQUE,
			password_hash TEXT NOT NULL,
			created_at    TEXT NOT NULL,
			last_login_at TEXT
		)`,
		`CREATE TABLE sessions (
			token_hash   TEXT PRIMARY KEY,
			admin_id     TEXT NOT NULL REFERENCES admins(id) ON DELETE CASCADE,
			csrf_token   TEXT NOT NULL,
			created_at   TEXT NOT NULL,
			last_seen_at TEXT NOT NULL,
			expires_at   TEXT NOT NULL
		)`,
		`CREATE INDEX sessions_admin ON sessions(admin_id)`,
		`CREATE TABLE audit (
			id         INTEGER PRIMARY KEY AUTOINCREMENT,
			at         TEXT NOT NULL,
			actor_id   TEXT,
			actor_name TEXT NOT NULL,
			action     TEXT NOT NULL,
			target     TEXT NOT NULL DEFAULT '',
			detail     TEXT NOT NULL DEFAULT '{}',
			ip         TEXT NOT NULL DEFAULT '',
			outcome    TEXT NOT NULL DEFAULT 'ok'
		)`,
		`CREATE TABLE settings (
			key        TEXT PRIMARY KEY,
			value      TEXT NOT NULL,
			updated_at TEXT NOT NULL
		)`,
		`CREATE TABLE secrets (
			name       TEXT PRIMARY KEY,
			nonce      BLOB NOT NULL,
			ciphertext BLOB NOT NULL,
			updated_at TEXT NOT NULL
		)`,
	}},
	{name: "hosts and their public keys", sql: []string{
		`CREATE TABLE hosts (
			id         TEXT PRIMARY KEY,
			name       TEXT NOT NULL,
			origins    TEXT NOT NULL,
			enabled    INTEGER NOT NULL DEFAULT 1,
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL
		)`,
		`CREATE TABLE host_keys (
			host_id    TEXT NOT NULL REFERENCES hosts(id) ON DELETE CASCADE,
			kid        TEXT NOT NULL,
			algorithm  TEXT NOT NULL,
			jwk        TEXT NOT NULL,
			thumbprint TEXT NOT NULL,
			created_at TEXT NOT NULL,
			PRIMARY KEY (host_id, kid)
		)`,
	}},
	{name: "image builds", sql: []string{
		`CREATE TABLE image_builds (
			id          INTEGER PRIMARY KEY AUTOINCREMENT,
			started_at  TEXT NOT NULL,
			finished_at TEXT,
			state       TEXT NOT NULL,
			started_by  TEXT NOT NULL,
			level       INTEGER NOT NULL,
			error       TEXT NOT NULL DEFAULT ''
		)`,
	}},
	{name: "host launch addresses", sql: []string{
		// 샌드박스 페이지가 호스트에 로그인 왕복(authorizeUrl)과 WebSocket(websocketUrl)으로 붙을 주소. 기존 호스트는 비어 있고, 고칠 때 채운다.
		`ALTER TABLE hosts ADD COLUMN authorize_url TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE hosts ADD COLUMN websocket_url TEXT NOT NULL DEFAULT ''`,
	}},
	{name: "sso identity on administrators", sql: []string{
		// 관리 콘솔 OIDC SSO 신원 연결(발급자 + 주체). 같은 공급자의 다른 계정이 이메일을 가로채지 못하게 유일 인덱스로 묶는다.
		`ALTER TABLE admins ADD COLUMN sso_issuer TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE admins ADD COLUMN sso_subject TEXT NOT NULL DEFAULT ''`,
		`CREATE UNIQUE INDEX admins_sso_identity ON admins(sso_issuer, sso_subject) WHERE sso_issuer != '' AND sso_subject != ''`,
	}},
	{name: "server-side sso id token on sessions", sql: []string{
		// RP-initiated 로그아웃용 id_token_hint와 발급자를 쿠키 대신 서버 세션에 보관한다(크기 제한·경로 노출·교차 발급자 누출 방지).
		`ALTER TABLE sessions ADD COLUMN sso_id_token TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE sessions ADD COLUMN sso_issuer TEXT NOT NULL DEFAULT ''`,
	}},
}

// migrate는 DB를 target판까지 올린다. DB가 더 새 판이면 이 서버로는 다루지 못하므로 거절한다.
func migrate(ctx context.Context, db *sql.DB, target int) error {
	var current int
	if err := db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&current); err != nil {
		return fmt.Errorf("read schema version: %w", err)
	}
	if current > len(migrations) {
		return fmt.Errorf("database schema version %d is newer than this server supports (%d); run a newer server", current, len(migrations))
	}
	for version := current + 1; version <= target; version++ {
		m := migrations[version-1]
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			return fmt.Errorf("migration %d: %w", version, err)
		}
		for _, statement := range m.sql {
			if _, err := tx.ExecContext(ctx, statement); err != nil {
				tx.Rollback()
				return fmt.Errorf("migration %d (%s): %w", version, m.name, err)
			}
		}
		// PRAGMA는 매개변수를 받지 못하므로 정수에서 만든 문자열을 쓴다. 같은 트랜잭션이라 판 번호와 스키마가 함께 바뀐다.
		if _, err := tx.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", version)); err != nil {
			tx.Rollback()
			return fmt.Errorf("migration %d: record version: %w", version, err)
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("migration %d: %w", version, err)
		}
		slog.Info("database migrated", "version", version, "name", m.name)
	}
	return nil
}
