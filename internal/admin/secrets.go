package admin

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// KeyFile은 비밀값을 암호화하는 키가 든 파일 이름이다(데이터 폴더 안, 0600).
const KeyFile = "secret.key"

// secretBox는 AES-256-GCM으로 비밀값을 봉인한다. 비밀값 이름을 추가 인증 데이터로 묶어,
// 다른 이름 자리로 옮긴 암호문은 풀리지 않게 한다.
type secretBox struct{ aead cipher.AEAD }

func openSecretBox(dir string) (*secretBox, error) {
	path := filepath.Join(dir, KeyFile)
	key, err := os.ReadFile(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		key = make([]byte, 32)
		if _, err := rand.Read(key); err != nil {
			return nil, err
		}
		// 임시 파일(0600)에 32바이트를 완전히 쓰고 sync한 뒤 os.Link로 원자적으로 배치한다.
		// 동시에 뜬 다른 서버가 먼저 만들었다면 EEXIST가 나므로 덮어쓰지 않고 그 키를 읽는다.
		tmp, err := os.CreateTemp(dir, ".secret.key-*")
		if err != nil {
			return nil, fmt.Errorf("create %s: %w", KeyFile, err)
		}
		tmpName := tmp.Name()
		if _, err := tmp.Write(key); err != nil {
			tmp.Close()
			os.Remove(tmpName)
			return nil, fmt.Errorf("write %s: %w", KeyFile, err)
		}
		if err := tmp.Sync(); err != nil {
			tmp.Close()
			os.Remove(tmpName)
			return nil, fmt.Errorf("sync %s: %w", KeyFile, err)
		}
		if err := tmp.Close(); err != nil {
			os.Remove(tmpName)
			return nil, err
		}
		linkErr := os.Link(tmpName, path)
		os.Remove(tmpName)
		if errors.Is(linkErr, os.ErrExist) {
			return openSecretBox(dir)
		}
		if linkErr != nil {
			return nil, fmt.Errorf("install %s: %w", KeyFile, linkErr)
		}
	case err != nil:
		return nil, fmt.Errorf("read %s: %w", KeyFile, err)
	}
	if len(key) != 32 {
		return nil, fmt.Errorf("%s must hold exactly 32 bytes, found %d", KeyFile, len(key))
	}
	if info, err := os.Stat(path); err == nil && info.Mode().Perm()&0o077 != 0 {
		if err := os.Chmod(path, 0o600); err != nil {
			return nil, fmt.Errorf("restrict %s permissions: %w", KeyFile, err)
		}
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &secretBox{aead: aead}, nil
}

func (b *secretBox) seal(name string, plaintext []byte) (nonce, ciphertext []byte, err error) {
	nonce = make([]byte, b.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, nil, err
	}
	return nonce, b.aead.Seal(nil, nonce, plaintext, []byte(name)), nil
}

func (b *secretBox) open(name string, nonce, ciphertext []byte) ([]byte, error) {
	if len(nonce) != b.aead.NonceSize() {
		return nil, errors.New("stored secret has an invalid nonce")
	}
	return b.aead.Open(nil, nonce, ciphertext, []byte(name))
}

// putSecret은 비밀값 하나를 암호화해 저장한다(이미 있으면 바꾼다).
func (s *Store) putSecret(ctx context.Context, q execer, name, value string) error {
	nonce, ciphertext, err := s.secrets.seal(name, []byte(value))
	if err != nil {
		return err
	}
	_, err = q.ExecContext(ctx, `INSERT INTO secrets(name, nonce, ciphertext, updated_at) VALUES (?, ?, ?, ?)
		ON CONFLICT(name) DO UPDATE SET nonce = excluded.nonce, ciphertext = excluded.ciphertext, updated_at = excluded.updated_at`,
		name, nonce, ciphertext, stamp(s.now()))
	return err
}

// getSecret은 비밀값을 풀어 돌려준다. 없으면 found가 false다. 키가 바뀌었거나 값이 망가졌으면 에러다.
func (s *Store) getSecret(ctx context.Context, q execer, name string) (value string, found bool, err error) {
	var nonce, ciphertext []byte
	err = q.QueryRowContext(ctx, "SELECT nonce, ciphertext FROM secrets WHERE name = ?", name).Scan(&nonce, &ciphertext)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	plain, err := s.secrets.open(name, nonce, ciphertext)
	if err != nil {
		return "", true, fmt.Errorf("decrypt secret %q: %w", name, err)
	}
	return string(plain), true, nil
}

func (s *Store) hasSecret(ctx context.Context, q execer, name string) (bool, error) {
	var one int
	err := q.QueryRowContext(ctx, "SELECT 1 FROM secrets WHERE name = ?", name).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

func (s *Store) deleteSecret(ctx context.Context, q execer, name string) error {
	_, err := q.ExecContext(ctx, "DELETE FROM secrets WHERE name = ?", name)
	return err
}
