package admin

import (
	"context"
	"crypto"
	"crypto/ed25519"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"sync/atomic"
)

// 호스트나 키를 찾을 수 없을 때의 오류다. 프록시 세션이 JWT를 검증할 때 쓴다.
var (
	ErrNoSuchHost   = errors.New("no such host")
	ErrHostDisabled = errors.New("host is disabled")
	ErrNoSuchKey    = errors.New("no such key")
)

// VerificationKey는 호스트가 서명한 JWT를 검증할 공개키다.
type VerificationKey struct {
	Algorithm string
	Public    crypto.PublicKey
}

// VerificationKey는 호스트 id와 kid로 JWT 검증용 공개키를 찾는다. 외부 호출 없이 SQLite만 읽는다.
// 호스트가 없으면 [ErrNoSuchHost], 꺼져 있으면 [ErrHostDisabled], 키가 없으면 [ErrNoSuchKey]다.
// 저장된 키를 읽지 못하면 그 이유를 돌려준다(키는 저장할 때 검증하므로 DB가 깨진 경우다).
func (s *Store) VerificationKey(ctx context.Context, hostID, kid string) (VerificationKey, error) {
	var enabled int
	err := s.db.QueryRowContext(ctx, "SELECT enabled FROM hosts WHERE id = ?", hostID).Scan(&enabled)
	if errors.Is(err, sql.ErrNoRows) {
		return VerificationKey{}, ErrNoSuchHost
	}
	if err != nil {
		return VerificationKey{}, err
	}
	if enabled == 0 {
		return VerificationKey{}, ErrHostDisabled
	}
	var algorithm, jwk string
	err = s.db.QueryRowContext(ctx, "SELECT algorithm, jwk FROM host_keys WHERE host_id = ? AND kid = ?", hostID, kid).Scan(&algorithm, &jwk)
	if errors.Is(err, sql.ErrNoRows) {
		return VerificationKey{}, ErrNoSuchKey
	}
	if err != nil {
		return VerificationKey{}, err
	}
	public, err := publicKeyFromJWK(algorithm, jwk)
	if err != nil {
		return VerificationKey{}, fmt.Errorf("stored key %q of host %q is unreadable: %w", kid, hostID, err)
	}
	return VerificationKey{Algorithm: algorithm, Public: public}, nil
}

// publicKeyFromJWK는 저장할 때 정규화한 JWK에서 crypto 공개키를 만든다.
func publicKeyFromJWK(algorithm, jwk string) (crypto.PublicKey, error) {
	var members map[string]string
	if err := json.Unmarshal([]byte(jwk), &members); err != nil {
		return nil, err
	}
	decode := func(name string) ([]byte, error) { return base64.RawURLEncoding.DecodeString(members[name]) }
	switch algorithm {
	case AlgEdDSA:
		x, err := decode("x")
		if err != nil || len(x) != ed25519.PublicKeySize || members["crv"] != "Ed25519" {
			return nil, errors.New("malformed Ed25519 key")
		}
		return ed25519.PublicKey(x), nil
	case AlgES256:
		x, errX := decode("x")
		y, errY := decode("y")
		if errX != nil || errY != nil || len(x) != 32 || len(y) != 32 || members["crv"] != "P-256" {
			return nil, errors.New("malformed P-256 key")
		}
		return ecdsaPublic(x, y)
	}
	return nil, fmt.Errorf("unsupported algorithm %q", algorithm)
}

// hostsChangedHook은 호스트를 끄거나 지울 때, 키를 지울 때 커밋 뒤에 부를 함수다.
type hostsChangedHook struct{ fn atomic.Pointer[func()] }

// OnHostsChanged는 호스트를 고치거나 지우거나 키를 지운 변경이 커밋된 직후 fn을 부르게 한다.
// 열린 프록시 세션이 꺼진 호스트를 곧바로 따라가게 하는 연결이다. 다시 부르면 이전 함수를 바꾼다.
func (s *Store) OnHostsChanged(fn func()) { s.hostsChanged.fn.Store(&fn) }

func (s *Store) notifyHostsChanged() {
	s.hostsVer.Add(1)
	if fn := s.hostsChanged.fn.Load(); fn != nil {
		(*fn)()
	}
}
