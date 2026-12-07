package admin

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSetupCodeIsIssuedAsAPrivateFileAndNeverLogged(t *testing.T) {
	logs := captureLogs(t)
	s := newTestStore(t)
	ctx := context.Background()
	required, err := s.SetupRequired(ctx)
	if err != nil || !required {
		t.Fatalf("SetupRequired = %v, %v", required, err)
	}
	path, err := s.PrepareSetupCode(ctx)
	if err != nil || path != filepath.Join(s.dir, SetupCodeFile) {
		t.Fatalf("PrepareSetupCode = %q, %v", path, err)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("setup code file = %v, %v; want mode 0600", info, err)
	}
	code := strings.TrimSpace(readFile(t, path))
	if len(normalizeSetupCode(code)) != 24 {
		t.Fatalf("code %q has %d characters, want 24", code, len(normalizeSetupCode(code)))
	}
	// 코드는 DB에도, 로그에도 없다(해시만 있다).
	var stored string
	if err := s.db.QueryRow("SELECT value FROM settings WHERE key = ?", settingSetupCodeHash).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(stored, normalizeSetupCode(code)) || stored != hashToken(normalizeSetupCode(code)) {
		t.Fatalf("stored value %q is not the hash of the code", stored)
	}
	if strings.Contains(logs.String(), normalizeSetupCode(code)) {
		t.Fatal("the setup code appears in the logs")
	}
	// 임시 파일이 남지 않는다.
	entries, _ := os.ReadDir(s.dir)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".setup-code-") {
			t.Errorf("leftover temp file %s", e.Name())
		}
	}
}

func TestSetupCodeWorksOnceThenIsInvalid(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	path, err := s.PrepareSetupCode(ctx)
	if err != nil {
		t.Fatal(err)
	}
	code := readFile(t, path)
	who := Actor{IP: "192.0.2.9"}

	_, e := s.Setup(ctx, "WRONG-CODE", "owner", testPassword, who)
	mustFailWith(t, e, 403, "invalid_setup_code", "wrong_code")

	// 하이픈·공백·소문자는 같은 코드로 본다.
	admin, e := s.Setup(ctx, " "+strings.ToLower(code)+" ", "owner", testPassword, who)
	mustOK(t, e)
	if admin.Name != "owner" || admin.ID == "" {
		t.Fatalf("admin = %+v", admin)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("setup code file still exists after use: %v", err)
	}
	// 같은 코드를 다시 쓸 수 없다.
	_, e = s.Setup(ctx, code, "second", testPassword, who)
	mustFailWith(t, e, 409, "conflict", "setup_done")
	if required, _ := s.SetupRequired(ctx); required {
		t.Fatal("SetupRequired is still true")
	}
	var count int
	if err := s.db.QueryRow("SELECT COUNT(*) FROM settings WHERE key = ?", settingSetupCodeHash).Scan(&count); err != nil || count != 0 {
		t.Fatalf("setup code hash still stored (%d, %v)", count, err)
	}
}

func TestSetupCodeFailuresAreRateLimitedAndWeakInputIsRefused(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	path, _ := s.PrepareSetupCode(ctx)
	code := readFile(t, path)
	who := Actor{IP: "192.0.2.9"}
	// 코드는 맞아도 암호가 약하면 거절하고, 코드는 그대로 남는다.
	_, e := s.Setup(ctx, code, "owner", "short", who)
	mustFailWith(t, e, 422, "invalid_value", "password_short")
	_, e = s.Setup(ctx, code, "", testPassword, who)
	mustFailWith(t, e, 422, "invalid_value", "required")
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("a refused setup consumed the code: %v", err)
	}
	for i := 0; i < ipLimit; i++ {
		s.Setup(ctx, "BADCODE", "owner", testPassword, who)
	}
	_, e = s.Setup(ctx, code, "owner", testPassword, who)
	mustFailWith(t, e, 429, "rate_limited", "")
	if e.RetryAfter <= 0 {
		t.Errorf("RetryAfter = %d", e.RetryAfter)
	}
	// 다른 주소에서는 막히지 않는다.
	if _, e := s.Setup(ctx, code, "owner", testPassword, Actor{IP: "192.0.2.10"}); e != nil {
		t.Fatalf("setup from another address: %v", e)
	}
}

func TestSetupCodeIsReissuedOnRestartAndRemovedOnceAnAdminExists(t *testing.T) {
	dir := t.TempDir()
	clock := newClock()
	s := openTestStore(t, dir, clock)
	ctx := context.Background()
	path, _ := s.PrepareSetupCode(ctx)
	first := readFile(t, path)
	s.Close()
	s2 := openTestStore(t, dir, clock)
	path, _ = s2.PrepareSetupCode(ctx)
	second := readFile(t, path)
	if first == second {
		t.Fatal("a restart reused the old setup code")
	}
	if _, e := s2.Setup(ctx, first, "owner", testPassword, Actor{IP: "192.0.2.1"}); e == nil {
		t.Fatal("the old code still works after a restart")
	}
	if _, e := s2.Setup(ctx, second, "owner", testPassword, Actor{IP: "192.0.2.1"}); e != nil {
		t.Fatal(e)
	}
	// 관리자가 있으면 다시 시작해도 코드를 만들지 않는다.
	s2.Close()
	s3 := openTestStore(t, dir, clock)
	if path, err := s3.PrepareSetupCode(ctx); err != nil || path != "" {
		t.Fatalf("PrepareSetupCode with an admin = %q, %v", path, err)
	}
	if _, err := os.Stat(filepath.Join(dir, SetupCodeFile)); !os.IsNotExist(err) {
		t.Fatalf("setup code file exists with an admin present: %v", err)
	}
}

func TestPasswordsAreStoredAsArgon2idHashes(t *testing.T) {
	s := newTestStore(t)
	admin := s.firstAdmin(t, "owner", testPassword)
	var hash string
	if err := s.db.QueryRow("SELECT password_hash FROM admins WHERE id = ?", admin.ID).Scan(&hash); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(hash, "$argon2id$v=19$") || strings.Contains(hash, testPassword) {
		t.Fatalf("stored hash = %q", hash)
	}
	if ok, err := verifyPassword(testPassword, hash); err != nil || !ok {
		t.Fatalf("verify right password = %v, %v", ok, err)
	}
	if ok, _ := verifyPassword(testPassword+"x", hash); ok {
		t.Fatal("a wrong password verified")
	}
	if _, err := verifyPassword("x", "not a hash"); err == nil {
		t.Fatal("a malformed hash did not error")
	}
}

func TestLoginRecordsSuccessAndFailureWithoutSecrets(t *testing.T) {
	logs := captureLogs(t)
	s := newTestStore(t)
	ctx := context.Background()
	s.firstAdmin(t, "owner", testPassword)
	who := Actor{IP: "198.51.100.4"}

	_, e := s.Login(ctx, "owner", "not the password", who)
	mustFailWith(t, e, 401, "invalid_credentials", "wrong_password")
	_, e = s.Login(ctx, "nobody", testPassword, who) // 없는 이름 칸에 암호를 잘못 넣은 경우
	mustFailWith(t, e, 401, "invalid_credentials", "unknown_name")
	if e.Message != "name or password is wrong" {
		t.Errorf("message = %q", e.Message)
	}
	session, e := s.Login(ctx, "OWNER", testPassword, who) // 이름은 대소문자를 가리지 않는다
	mustOK(t, e)
	if session.Token == "" || session.CSRF == "" || !session.ExpiresAt.After(s.clock.Now()) || session.Admin.Name != "owner" {
		t.Fatalf("session = %+v", session)
	}

	page, err := s.ListAudit(ctx, AuditQuery{Category: "session."})
	if err != nil || page.Total != 3 {
		t.Fatalf("audit = %+v, %v", page, err)
	}
	actions := []string{page.Entries[2].Action + "/" + page.Entries[2].Outcome, page.Entries[1].Action + "/" + page.Entries[1].Outcome, page.Entries[0].Action + "/" + page.Entries[0].Outcome}
	want := []string{"session.login_failed/failed", "session.login_failed/failed", "session.login/ok"}
	for i := range want {
		if actions[i] != want[i] {
			t.Errorf("audit[%d] = %s, want %s", i, actions[i], want[i])
		}
	}
	if page.Entries[0].IP != "198.51.100.4" || page.Entries[0].Actor != "owner" {
		t.Errorf("success entry = %+v", page.Entries[0])
	}
	all := ""
	for _, entry := range page.Entries {
		all += entry.Actor + entry.Target + entry.IP
		for k, v := range entry.Detail {
			all += k + toString(v)
		}
	}
	for _, secret := range []string{testPassword, "not the password", session.Token, session.CSRF} {
		if strings.Contains(all, secret) || strings.Contains(logs.String(), secret) {
			t.Errorf("a secret leaked into the audit log or logs: %q", secret)
		}
	}
	// 세션 토큰은 DB에 해시로만 있다.
	var stored string
	if err := s.db.QueryRow("SELECT token_hash FROM sessions").Scan(&stored); err != nil || stored == session.Token || stored != hashToken(session.Token) {
		t.Fatalf("stored token = %q, %v", stored, err)
	}
}

func TestLoginIsRateLimitedPerAddressAndPerName(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	s.firstAdmin(t, "owner", testPassword)
	who := Actor{IP: "198.51.100.4"}
	for i := 0; i < ipLimit; i++ {
		_, e := s.Login(ctx, "owner", "wrong password 1", who)
		mustFailWith(t, e, 401, "invalid_credentials", "")
	}
	_, e := s.Login(ctx, "owner", testPassword, who) // 맞는 암호도 한도 뒤에는 거절한다
	mustFailWith(t, e, 429, "rate_limited", "")
	if e.RetryAfter <= 0 {
		t.Errorf("RetryAfter = %d", e.RetryAfter)
	}
	// 창이 지나면 다시 시도할 수 있다.
	s.clock.Advance(failureWindow + time.Second)
	if _, e := s.Login(ctx, "owner", testPassword, who); e != nil {
		t.Fatalf("login after the window: %v", e)
	}
	// 같은 이름을 여러 주소에서 두드려도 이름 쪽 한도에 걸린다.
	for i := 0; i < nameLimit; i++ {
		s.Login(ctx, "owner", "wrong password 1", Actor{IP: "203.0.113." + string(rune('1'+i%9)) + string(rune('0'+i/9))})
	}
	_, e = s.Login(ctx, "owner", testPassword, Actor{IP: "203.0.113.200"})
	mustFailWith(t, e, 429, "rate_limited", "")
	s.clock.Advance(failureWindow + time.Second)
	// 실패한 로그인은 원인을 담고 있어 API 계층이 로그에 남긴다.
	_, e = s.Login(ctx, "owner", "x", Actor{IP: "203.0.113.251"})
	mustFailWith(t, e, 401, "invalid_credentials", "wrong_password")
	if e.Cause == nil || !strings.Contains(e.Cause.Error(), "owner") {
		t.Fatalf("a refused sign-in carries no cause: %+v", e)
	}
}

func TestSessionsExpireByLifetimeAndIdleTime(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	s.firstAdmin(t, "owner", testPassword)

	session := s.login(t, "owner", testPassword)
	p, e := s.Authenticate(ctx, session.Token)
	mustOK(t, e)
	if p.Admin.Name != "owner" || p.CSRF != session.CSRF {
		t.Fatalf("principal = %+v", p)
	}
	for _, bad := range []string{"", "nope", strings.Repeat("a", 300)} {
		_, e := s.Authenticate(ctx, bad)
		mustFailWith(t, e, 401, "unauthenticated", "")
	}

	// 오래 쓰지 않으면 끝난다.
	s.clock.Advance(s.idle + time.Minute)
	_, e = s.Authenticate(ctx, session.Token)
	mustFailWith(t, e, 401, "unauthenticated", "")
	var n int
	if err := s.db.QueryRow("SELECT COUNT(*) FROM sessions").Scan(&n); err != nil || n != 0 {
		t.Fatalf("expired session was kept (%d, %v)", n, err)
	}

	// 계속 써도 절대 수명이 지나면 끝난다.
	session = s.login(t, "owner", testPassword)
	for i := 0; i < 8; i++ {
		s.clock.Advance(100 * time.Minute)
		_, e := s.Authenticate(ctx, session.Token)
		if s.clock.Now().Before(session.ExpiresAt) {
			mustOK(t, e) // 쓰는 동안은 수명 안에서 이어진다
			continue
		}
		mustFailWith(t, e, 401, "unauthenticated", "") // 수명이 지나면 계속 써도 끝난다
		return
	}
	t.Fatalf("the session was still valid at %v, past its expiry %v", s.clock.Now(), session.ExpiresAt)
}

func TestLogoutEndsTheSessionAndIsRecorded(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	s.firstAdmin(t, "owner", testPassword)
	session := s.login(t, "owner", testPassword)
	p, _ := s.Authenticate(ctx, session.Token)
	mustOK(t, s.Logout(ctx, p, "192.0.2.1"))
	_, e := s.Authenticate(ctx, session.Token)
	mustFailWith(t, e, 401, "unauthenticated", "")
	page, _ := s.ListAudit(ctx, AuditQuery{Category: "session.logout"})
	if page.Total != 1 {
		t.Fatalf("logout entries = %d", page.Total)
	}
}

func TestAdminAccountManagement(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	owner := s.firstAdmin(t, "owner", testPassword)
	who := s.actor(owner)

	second, e := s.CreateAdmin(ctx, who, "helper", testPassword2)
	mustOK(t, e)
	_, e = s.CreateAdmin(ctx, who, "HELPER", testPassword2)
	mustFailWith(t, e, 409, "conflict", "name_taken")
	_, e = s.CreateAdmin(ctx, who, "third", "short")
	mustFailWith(t, e, 422, "invalid_value", "password_short")
	_, e = s.CreateAdmin(ctx, who, "third", "third")
	mustFailWith(t, e, 422, "invalid_value", "password_short")
	admins, err := s.ListAdmins(ctx)
	if err != nil || len(admins) != 2 || admins[0].Name != "helper" {
		t.Fatalf("admins = %+v, %v", admins, err)
	}

	// 자기 자신과 마지막 관리자는 지울 수 없다.
	mustFailWith(t, s.DeleteAdmin(ctx, who, owner.ID), 409, "conflict", "self_delete")
	mustFailWith(t, s.DeleteAdmin(ctx, who, "a_missing"), 404, "not_found", "")

	helperSession := s.login(t, "helper", testPassword2)
	helperPrincipal, _ := s.Authenticate(ctx, helperSession.Token)
	mustOK(t, s.DeleteAdmin(ctx, who, second.ID))
	if _, e := s.Authenticate(ctx, helperSession.Token); e == nil {
		t.Fatal("a deleted administrator's session still works")
	}
	mustFailWith(t, s.DeleteAdmin(ctx, s.actor(helperPrincipal.Admin), owner.ID), 409, "conflict", "last_admin")

	page, _ := s.ListAudit(ctx, AuditQuery{Category: "admin."})
	if page.Total != 2 { // create + delete (실패한 시도는 기록하지 않는다)
		t.Fatalf("admin audit entries = %d: %+v", page.Total, page.Entries)
	}
}

func TestChangePassword(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	owner := s.firstAdmin(t, "owner", testPassword)
	helper, e := s.CreateAdmin(ctx, s.actor(owner), "helper", testPassword2)
	mustOK(t, e)

	ownerSession := s.login(t, "owner", testPassword)
	ownerOther := s.login(t, "owner", testPassword)
	ownerP, _ := s.Authenticate(ctx, ownerSession.Token)

	// 자기 암호: 현재 암호를 확인한다.
	mustFailWith(t, s.ChangePassword(ctx, ownerP, "192.0.2.1", owner.ID, "wrong current", "a brand new passphrase"), 422, "invalid_value", "current_password_wrong")
	mustFailWith(t, s.ChangePassword(ctx, ownerP, "192.0.2.1", owner.ID, testPassword, "short"), 422, "invalid_value", "password_short")
	mustFailWith(t, s.ChangePassword(ctx, ownerP, "192.0.2.1", owner.ID, testPassword, "OWNER"), 422, "invalid_value", "")
	mustOK(t, s.ChangePassword(ctx, ownerP, "192.0.2.1", owner.ID, testPassword, "a brand new passphrase"))
	if _, e := s.Authenticate(ctx, ownerSession.Token); e != nil {
		t.Fatalf("the current session ended after changing one's own password: %v", e)
	}
	if _, e := s.Authenticate(ctx, ownerOther.Token); e == nil {
		t.Fatal("another session of the same administrator survived a password change")
	}
	if _, e := s.Login(ctx, "owner", testPassword, Actor{IP: "192.0.2.1"}); e == nil {
		t.Fatal("the old password still works")
	}
	s.login(t, "owner", "a brand new passphrase")

	// 다른 관리자의 암호는 현재 암호 확인 없이 바꾸고, 그 사람의 세션은 모두 끝난다.
	helperSession := s.login(t, "helper", testPassword2)
	mustOK(t, s.ChangePassword(ctx, ownerP, "192.0.2.1", helper.ID, "", "reset by the owner!"))
	if _, e := s.Authenticate(ctx, helperSession.Token); e == nil {
		t.Fatal("the helper's session survived a reset")
	}
	s.login(t, "helper", "reset by the owner!")
	mustFailWith(t, s.ChangePassword(ctx, ownerP, "192.0.2.1", "a_missing", "", "reset by the owner!"), 404, "not_found", "")

	// 자기 암호를 이어서 틀리면 막힌다.
	for i := 0; i < ipLimit; i++ {
		s.ChangePassword(ctx, ownerP, "192.0.2.1", owner.ID, "wrong current", "a brand new passphrase 2")
	}
	mustFailWith(t, s.ChangePassword(ctx, ownerP, "192.0.2.1", owner.ID, "a brand new passphrase", "a brand new passphrase 2"), 429, "rate_limited", "")

	page, _ := s.ListAudit(ctx, AuditQuery{Category: "admin.password_change"})
	if page.Total != 2 {
		t.Fatalf("password change entries = %d", page.Total)
	}
	for _, entry := range page.Entries {
		for k, v := range entry.Detail {
			if strings.Contains(k+toString(v), "passphrase") || strings.Contains(k+toString(v), "reset by") {
				t.Errorf("audit detail leaks a password: %v", entry.Detail)
			}
		}
	}
}

func toString(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case bool:
		if x {
			return "true"
		}
		return "false"
	}
	return ""
}
