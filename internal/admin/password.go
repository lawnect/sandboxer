package admin

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/crypto/argon2"
)

// PasswordParams는 argon2id 비용이다. 저장된 해시에 값이 같이 적히므로 나중에 올려도 옛 해시를 검증할 수 있다.
type PasswordParams struct {
	Time    uint32
	Memory  uint32 // KiB
	Threads uint8
}

// DefaultPasswordParams는 OWASP가 권하는 argon2id 범위(19 MiB·t=2 이상)보다 넉넉한 64 MiB다.
var DefaultPasswordParams = PasswordParams{Time: 2, Memory: 64 * 1024, Threads: 2}

const (
	argonKeyLength = 32
	argonSaltLen   = 16
	// MinPasswordLength는 새 암호의 최소 글자 수다.
	MinPasswordLength = 12
	maxPasswordBytes  = 1024
	maxLoginNameBytes = 256
)

// argonSem은 동시에 실행되는 argon2id 계산 수를 제한해 로그인 홍수로 메모리가 고갈되는 것을 막는다.
var argonSem = make(chan struct{}, 4)

func acquireArgon(ctx context.Context) error {
	select {
	case argonSem <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func releaseArgon() { <-argonSem }

func hashPassword(password string, p PasswordParams) (string, error) {
	return hashPasswordCtx(context.Background(), password, p)
}

func hashPasswordCtx(ctx context.Context, password string, p PasswordParams) (string, error) {
	if err := acquireArgon(ctx); err != nil {
		return "", err
	}
	defer releaseArgon()
	salt := make([]byte, argonSaltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	key := argon2.IDKey([]byte(password), salt, p.Time, p.Memory, p.Threads, argonKeyLength)
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s", argon2.Version, p.Memory, p.Time, p.Threads,
		base64.RawStdEncoding.EncodeToString(salt), base64.RawStdEncoding.EncodeToString(key)), nil
}

var errBadHash = errors.New("stored password hash is malformed")

// verifyPassword는 PHC 문자열의 값으로 다시 계산해 상수 시간으로 비교한다.
func verifyPassword(password, encoded string) (bool, error) {
	return verifyPasswordCtx(context.Background(), password, encoded)
}

func verifyPasswordCtx(ctx context.Context, password, encoded string) (bool, error) {
	if err := acquireArgon(ctx); err != nil {
		return false, err
	}
	defer releaseArgon()
	parts := strings.Split(encoded, "$")
	if len(parts) != 6 || parts[1] != "argon2id" {
		return false, errBadHash
	}
	var version int
	if _, err := fmt.Sscanf(parts[2], "v=%d", &version); err != nil || version != argon2.Version {
		return false, errBadHash
	}
	var p PasswordParams
	var threads uint
	if _, err := fmt.Sscanf(parts[3], "m=%d,t=%d,p=%d", &p.Memory, &p.Time, &threads); err != nil || threads == 0 || threads > 255 || p.Time == 0 || p.Memory == 0 || p.Memory > 1<<21 {
		return false, errBadHash
	}
	p.Threads = uint8(threads)
	salt, err := base64.RawStdEncoding.DecodeString(parts[4])
	if err != nil {
		return false, errBadHash
	}
	want, err := base64.RawStdEncoding.DecodeString(parts[5])
	if err != nil || len(want) == 0 {
		return false, errBadHash
	}
	got := argon2.IDKey([]byte(password), salt, p.Time, p.Memory, p.Threads, uint32(len(want)))
	return subtle.ConstantTimeCompare(got, want) == 1, nil
}

// checkPassword는 새 암호가 규칙을 지키는지 본다. field는 오류가 가리킬 입력 이름이다.
func checkPassword(field, password, name string) *Error {
	switch {
	case utf8.RuneCountInString(password) < MinPasswordLength:
		return invalid(field, "password_short", fmt.Sprintf("password must be at least %d characters", MinPasswordLength))
	case len(password) > maxPasswordBytes:
		return invalid(field, "too_long", "password is too long")
	case strings.EqualFold(password, name):
		return invalid(field, "password_is_name", "password must differ from the name")
	}
	return nil
}

// checkName은 관리자 이름 규칙이다: 앞뒤 공백 없이 1~64자, 제어 문자 없음.
func checkName(field, name string) *Error {
	n := utf8.RuneCountInString(name)
	switch {
	case n == 0:
		return invalid(field, "required", "name is required")
	case n > 64:
		return invalid(field, "too_long", "name is longer than 64 characters")
	case strings.TrimSpace(name) != name:
		return invalid(field, "bad_format", "name must not start or end with spaces")
	}
	for _, r := range name {
		if unicode.IsControl(r) {
			return invalid(field, "bad_format", "name must not contain control characters")
		}
	}
	return nil
}
