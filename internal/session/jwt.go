// Package session은 프록시 세션이다: 호스트가 서명한 JWT를 받아 검증하고, 무작위 세션 id를 돌려주고,
// Wisp 연결 하나를 그 세션에 묶는다.
//
// ## 목적
//   - 브라우저 WebSocket은 머리글을 못 싣고 에뮬레이터는 부팅 내내 Wisp URL 하나를 쓴다. 그래서 호스트가 서명한 JWT를
//     세션 id로 바꿔 두고, URL에는 그 id만 싣는다. 설정된 호스트만 프록시를 쓸 수 있다.
//   - 검증은 오프라인이다. 호스트의 공개키는 관리 콘솔 저장소에서 읽고 바깥을 부르지 않는다.
//
// ## 파이프라인
//
//	POST /sessions { token } → [Manager.Exchange](서명·클레임·jti) → 세션 id
//	  → GET /wisp/<id> → [Manager.Attach] → [Lease] → 만료·호스트 비활성이면 연결을 닫음
//
// ## 불변식
//   - 알고리즘은 EdDSA(Ed25519)와 ES256만 받는다. alg none·HMAC·RSA는 거절하고, 토큰 머리글의 alg가 저장된 키의 종류와 다르면 거절한다.
//   - 키는 항상 이 서버의 저장소에서 고른다. 토큰이 jwk·jku·x5c 같은 머리글로 키를 가져오려 하면 거절한다.
//   - jti는 만료 때까지 기억하고, 서명이 맞은 토큰의 jti만 기억한다(위조 토큰으로 기억 공간을 채울 수 없다).
//   - 세션 하나에 Wisp 연결은 하나다. 세션 id는 로그에 남기지 않는다.
package session

import (
	"bytes"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"math/big"
	"regexp"
	"strings"
	"time"
)

// 받는 알고리즘은 이 둘뿐이다.
const (
	AlgEdDSA = "EdDSA"
	AlgES256 = "ES256"
)

const (
	maxTokenBytes = 8 << 10
	maxClaimBytes = 256
)

var (
	kidPattern  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`)
	hostPattern = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)
)

// Claims는 검증을 마친 토큰의 내용이다.
type Claims struct {
	Issuer    string // 호스트 id
	Subject   string // 호스트가 정한 사용자 식별자(불투명)
	SessionID string // 호스트 쪽 세션 id
	JWTID     string
	KID       string
	IssuedAt  time.Time
	Expires   time.Time
}

// parsed는 서명을 확인하기 전의 토큰이다.
type parsed struct {
	alg, kid    string
	signingText string
	signature   []byte
	claims      rawClaims
}

type rawClaims struct {
	Iss string          `json:"iss"`
	Sub string          `json:"sub"`
	Sid string          `json:"sid"`
	Jti string          `json:"jti"`
	Aud json.RawMessage `json:"aud"`
	Iat json.RawMessage `json:"iat"`
	Exp json.RawMessage `json:"exp"`
	Nbf json.RawMessage `json:"nbf"`
}

// forbiddenHeaders는 토큰이 키를 스스로 가져오게 하는 머리글이다. 키는 서버 저장소에서만 고르므로 있으면 거절한다.
var forbiddenHeaders = []string{"jwk", "jku", "x5u", "x5c", "x5t", "x5t#S256", "crit", "zip"}

// parseToken은 컴팩트 JWS의 모양과 머리글·클레임 형식을 확인한다. 서명은 확인하지 않는다.
func parseToken(token string) (*parsed, error) {
	if len(token) == 0 || len(token) > maxTokenBytes {
		return nil, errors.New("the token is empty or larger than the limit")
	}
	parts := strings.Split(token, ".")
	if len(parts) != 3 || parts[0] == "" || parts[1] == "" || parts[2] == "" {
		// alg none 토큰은 서명 칸이 비어 있어 여기서 걸린다.
		return nil, errors.New("not a compact JWS with three non-empty parts (an unsigned token is refused)")
	}
	decode := base64.RawURLEncoding.Strict()
	headerBytes, err := decode.DecodeString(parts[0])
	if err != nil {
		return nil, errors.New("the header is not canonical base64url")
	}
	payloadBytes, err := decode.DecodeString(parts[1])
	if err != nil {
		return nil, errors.New("the payload is not canonical base64url")
	}
	signature, err := decode.DecodeString(parts[2])
	if err != nil {
		return nil, errors.New("the signature is not canonical base64url")
	}
	header, err := decodeObject(headerBytes)
	if err != nil {
		return nil, fmt.Errorf("the header: %w", err)
	}
	for _, name := range forbiddenHeaders {
		if _, found := header[name]; found {
			return nil, fmt.Errorf("the header carries %q, which this proxy never honors", name)
		}
	}
	var p parsed
	if err := stringField(header, "alg", &p.alg); err != nil {
		return nil, err
	}
	if err := stringField(header, "kid", &p.kid); err != nil {
		return nil, err
	}
	if _, found := header["typ"]; found {
		var typ string
		if err := stringField(header, "typ", &typ); err != nil || !strings.EqualFold(typ, "JWT") {
			return nil, errors.New("typ, when present, must be JWT")
		}
	}
	if p.alg != AlgEdDSA && p.alg != AlgES256 {
		return nil, fmt.Errorf("algorithm %q is not accepted (only EdDSA and ES256)", clip(p.alg))
	}
	if !kidPattern.MatchString(p.kid) {
		return nil, errors.New("the key ID is missing or malformed")
	}
	payload, err := decodeObject(payloadBytes)
	if err != nil {
		return nil, fmt.Errorf("the payload: %w", err)
	}
	// 표준 json.Unmarshal의 대소문자 무시 매칭을 피하기 위해 소문자 키만 정확히 읽는다.
	if err := optionalStringClaim(payload, "iss", &p.claims.Iss); err != nil {
		return nil, err
	}
	if err := optionalStringClaim(payload, "sub", &p.claims.Sub); err != nil {
		return nil, err
	}
	if err := optionalStringClaim(payload, "sid", &p.claims.Sid); err != nil {
		return nil, err
	}
	if err := optionalStringClaim(payload, "jti", &p.claims.Jti); err != nil {
		return nil, err
	}
	p.claims.Aud = payload["aud"]
	p.claims.Iat = payload["iat"]
	p.claims.Exp = payload["exp"]
	p.claims.Nbf = payload["nbf"]
	p.signingText = parts[0] + "." + parts[1]
	p.signature = signature
	return &p, nil
}

func optionalStringClaim(object map[string]json.RawMessage, name string, into *string) error {
	raw, found := object[name]
	if !found || string(raw) == "null" {
		return nil
	}
	if err := json.Unmarshal(raw, into); err != nil {
		return fmt.Errorf("the claims have the wrong types: %q is not a string", name)
	}
	return nil
}

// decodeObject는 JSON 객체 하나를 읽고, 같은 키가 두 번 나오면(해석기마다 다른 값을 고를 수 있다) 거절한다.
func decodeObject(data []byte) (map[string]json.RawMessage, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	token, err := dec.Token()
	if err != nil || token != json.Delim('{') {
		return nil, errors.New("is not a JSON object")
	}
	out := map[string]json.RawMessage{}
	for dec.More() {
		keyToken, err := dec.Token()
		key, ok := keyToken.(string)
		if err != nil || !ok {
			return nil, errors.New("is not valid JSON")
		}
		if _, dup := out[key]; dup {
			return nil, fmt.Errorf("repeats the key %q", clip(key))
		}
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return nil, errors.New("is not valid JSON")
		}
		out[key] = value
	}
	if _, err := dec.Token(); err != nil {
		return nil, errors.New("is not valid JSON")
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("has data after the object")
	}
	return out, nil
}

func stringField(object map[string]json.RawMessage, name string, into *string) error {
	raw, found := object[name]
	if !found {
		return fmt.Errorf("the header has no %q", name)
	}
	if err := json.Unmarshal(raw, into); err != nil {
		return fmt.Errorf("the header's %q is not a string", name)
	}
	return nil
}

func clip(s string) string {
	if len(s) > 40 {
		return s[:40] + "..."
	}
	return s
}

// numericDate는 JWT의 NumericDate(초, 소수 가능)를 시각으로 바꾼다.
func numericDate(name string, raw json.RawMessage) (time.Time, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return time.Time{}, fmt.Errorf("the %q claim is missing", name)
	}
	if c := raw[0]; c != '-' && (c < '0' || c > '9') {
		// 따옴표로 감싼 숫자 문자열은 시각이 아니다.
		return time.Time{}, fmt.Errorf("the %q claim is not a number", name)
	}
	f, err := json.Number(raw).Float64()
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) || f < 0 || f > 4e10 {
		return time.Time{}, fmt.Errorf("the %q claim is not a plausible time", name)
	}
	whole, frac := math.Modf(f)
	return time.Unix(int64(whole), int64(frac*1e9)).UTC(), nil
}

// verifySignature는 저장소의 공개키로 서명을 확인한다. 키 종류와 토큰의 alg는 이미 같음이 확인돼 있어야 한다.
func verifySignature(alg string, key crypto.PublicKey, signingText string, signature []byte) error {
	switch alg {
	case AlgEdDSA:
		pub, ok := key.(ed25519.PublicKey)
		if !ok || len(pub) != ed25519.PublicKeySize || len(signature) != ed25519.SignatureSize || !ed25519.Verify(pub, []byte(signingText), signature) {
			return errors.New("the EdDSA signature does not verify")
		}
	case AlgES256:
		pub, ok := key.(*ecdsa.PublicKey)
		if !ok || pub == nil || pub.Curve != elliptic.P256() || len(signature) != 64 {
			return errors.New("the ES256 signature does not verify")
		}
		digest := sha256.Sum256([]byte(signingText))
		r := new(big.Int).SetBytes(signature[:32])
		s := new(big.Int).SetBytes(signature[32:])
		if !ecdsa.Verify(pub, digest[:], r, s) {
			return errors.New("the ES256 signature does not verify")
		}
	default:
		return errors.New("unsupported algorithm")
	}
	return nil
}

// audiences는 aud 클레임(문자열 하나나 문자열 배열)을 목록으로 읽는다.
func audiences(raw json.RawMessage) ([]string, error) {
	if len(raw) == 0 {
		return nil, errors.New("the \"aud\" claim is missing")
	}
	var one string
	if err := json.Unmarshal(raw, &one); err == nil {
		return []string{one}, nil
	}
	var many []string
	if err := json.Unmarshal(raw, &many); err != nil || len(many) == 0 || len(many) > 16 {
		return nil, errors.New("the \"aud\" claim is neither a string nor a short list of strings")
	}
	return many, nil
}

// printable은 제어 문자와 DEL이 없는 UTF-8 문자열인지 본다.
func printable(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

func checkOpaque(name, value string, min int) error {
	switch {
	case len(value) < min:
		return fmt.Errorf("the %q claim is missing or too short", name)
	case len(value) > maxClaimBytes || !printable(value):
		return fmt.Errorf("the %q claim is too long or has control characters", name)
	}
	return nil
}
