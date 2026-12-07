package admin

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMigrationsAreRecordedAndIdempotent(t *testing.T) {
	dir := t.TempDir()
	clock := newClock()
	s := openTestStore(t, dir, clock)
	var version int
	if err := s.db.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != len(migrations) {
		t.Fatalf("user_version = %d, %v; want %d", version, err, len(migrations))
	}
	for _, table := range []string{"admins", "sessions", "audit", "settings", "secrets", "hosts", "host_keys", "image_builds"} {
		var name string
		if err := s.db.QueryRow("SELECT name FROM sqlite_master WHERE type = 'table' AND name = ?", table).Scan(&name); err != nil {
			t.Errorf("table %s missing: %v", table, err)
		}
	}
	s.Close()
	again := openTestStore(t, dir, clock) // 같은 폴더를 다시 열어도 마이그레이션이 다시 돌지 않는다
	if err := again.db.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != len(migrations) {
		t.Fatalf("after reopen user_version = %d, %v", version, err)
	}
}

func TestMigrationUpgradesAnOlderDatabaseWithoutLosingData(t *testing.T) {
	dir := t.TempDir()
	db, err := sql.Open("sqlite", "file:"+filepath.Join(dir, DatabaseFile))
	if err != nil {
		t.Fatal(err)
	}
	if err := migrate(context.Background(), db, 1); err != nil { // 판 1만 있던 옛 DB
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO settings(key, value, updated_at) VALUES ('kept', 'yes', '2026-01-01T00:00:00.000Z')`); err != nil {
		t.Fatal(err)
	}
	db.Close()

	s := openTestStore(t, dir, newClock())
	var version int
	if err := s.db.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != len(migrations) {
		t.Fatalf("user_version = %d, %v; want %d", version, err, len(migrations))
	}
	value, found, err := s.getSetting(context.Background(), s.db, "kept")
	if err != nil || !found || value != "yes" {
		t.Fatalf("setting after upgrade = %q, %v, %v", value, found, err)
	}
	if _, err := s.db.Exec("SELECT COUNT(*) FROM hosts"); err != nil {
		t.Fatalf("hosts table missing after upgrade: %v", err)
	}
}

func TestOpenRefusesADatabaseFromANewerServer(t *testing.T) {
	dir := t.TempDir()
	db, err := sql.Open("sqlite", "file:"+filepath.Join(dir, DatabaseFile))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("PRAGMA user_version = 99"); err != nil {
		t.Fatal(err)
	}
	db.Close()
	_, err = Open(dir, Options{})
	if err == nil || !strings.Contains(err.Error(), "newer") {
		t.Fatalf("Open error = %v, want a newer-schema refusal", err)
	}
}

func TestDataDirectoryAndKeyFileArePrivate(t *testing.T) {
	parent := t.TempDir()
	dir := filepath.Join(parent, "data")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	s := openTestStore(t, dir, newClock())
	info, err := os.Stat(s.dir)
	if err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("data dir mode = %v, %v; want 0700", info.Mode().Perm(), err)
	}
	info, err = os.Stat(filepath.Join(s.dir, KeyFile))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("key file mode = %v, %v; want 0600", info.Mode().Perm(), err)
	}
	// 느슨해진 권한은 다시 열 때 조인다.
	if err := os.Chmod(filepath.Join(s.dir, KeyFile), 0o644); err != nil {
		t.Fatal(err)
	}
	s.Close()
	openTestStore(t, dir, newClock())
	info, _ = os.Stat(filepath.Join(dir, KeyFile))
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("key file mode after reopen = %v, want 0600", info.Mode().Perm())
	}
}

func TestSecretsAreEncryptedAtRestAndBoundToTheirName(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	const plain = "s3cret-value-that-must-not-leak"
	if err := s.putSecret(ctx, s.db, "alpha", plain); err != nil {
		t.Fatal(err)
	}
	var nonce, ciphertext []byte
	if err := s.db.QueryRow("SELECT nonce, ciphertext FROM secrets WHERE name = 'alpha'").Scan(&nonce, &ciphertext); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(ciphertext), plain) || strings.Contains(string(nonce), plain) {
		t.Fatal("the stored secret contains the plaintext")
	}
	got, found, err := s.getSecret(ctx, s.db, "alpha")
	if err != nil || !found || got != plain {
		t.Fatalf("getSecret = %q, %v, %v", got, found, err)
	}
	// 다른 이름 자리로 옮긴 암호문은 풀리지 않는다.
	if _, err := s.db.Exec("INSERT INTO secrets(name, nonce, ciphertext, updated_at) VALUES ('beta', ?, ?, 'x')", nonce, ciphertext); err != nil {
		t.Fatal(err)
	}
	if _, found, err := s.getSecret(ctx, s.db, "beta"); !found || err == nil {
		t.Fatalf("a ciphertext moved to another name was readable (found=%v err=%v)", found, err)
	}
	// 같은 값을 두 번 저장하면 nonce가 달라진다.
	var nonce2 []byte
	if err := s.putSecret(ctx, s.db, "alpha", plain); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRow("SELECT nonce FROM secrets WHERE name = 'alpha'").Scan(&nonce2); err != nil || string(nonce) == string(nonce2) {
		t.Fatalf("nonce reused: %v", err)
	}
	// 키 파일이 사라지면 새 키가 만들어지고 옛 비밀값은 풀리지 않는다.
	s.Close()
	if err := os.Remove(filepath.Join(s.dir, KeyFile)); err != nil {
		t.Fatal(err)
	}
	reopened := openTestStore(t, s.dir, newClock())
	if _, found, err := reopened.getSecret(ctx, reopened.db, "alpha"); !found || err == nil {
		t.Fatalf("secret readable with a different key (found=%v err=%v)", found, err)
	}
}
