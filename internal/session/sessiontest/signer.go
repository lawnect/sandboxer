// Package sessiontest는 프록시 세션 시험에서 호스트 역할로 JWT에 서명하는 도구다.
//
// 시험 코드에서만 쓴다. 운영 서버는 호스트의 비밀키를 갖지 않고 공개키만 저장한다.
package sessiontest

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"strings"
	"time"
)

// Signer는 호스트의 서명 키 한 쌍이다.
type Signer struct {
	KID     string
	Alg     string // EdDSA 또는 ES256
	private crypto.Signer
	public  crypto.PublicKey
}

// NewEd25519는 EdDSA 서명 키를 만든다.
func NewEd25519(kid string) *Signer {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		panic(err)
	}
	return &Signer{KID: kid, Alg: "EdDSA", private: priv, public: pub}
}

// NewES256은 P-256 서명 키를 만든다.
func NewES256(kid string) *Signer {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		panic(err)
	}
	return &Signer{KID: kid, Alg: "ES256", private: priv, public: &priv.PublicKey}
}

// JWK는 관리 콘솔에 등록할 공개키(JWK)다.
func (s *Signer) JWK() string {
	b64 := base64.RawURLEncoding.EncodeToString
	switch pub := s.public.(type) {
	case ed25519.PublicKey:
		out, _ := json.Marshal(map[string]string{"kty": "OKP", "crv": "Ed25519", "x": b64(pub)})
		return string(out)
	case *ecdsa.PublicKey:
		out, _ := json.Marshal(map[string]string{"kty": "EC", "crv": "P-256", "x": b64(pub.X.FillBytes(make([]byte, 32))), "y": b64(pub.Y.FillBytes(make([]byte, 32)))})
		return string(out)
	}
	panic("unknown key type")
}

// PEM은 관리 콘솔에 등록할 공개키(SPKI PEM)다.
func (s *Signer) PEM() string {
	der, err := x509.MarshalPKIXPublicKey(s.public)
	if err != nil {
		panic(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}))
}

// Claims는 호스트가 JWT에 싣는 클레임이다.
type Claims struct {
	Iss, Aud, Sub, Sid, Jti string
	Iat, Exp                time.Time
}

var counter uint64

// NewClaims는 지금 발급해 lifetime 뒤에 만료되는 클레임을 만든다. jti는 매번 새 값이다.
func NewClaims(iss, aud string, now time.Time, lifetime time.Duration) Claims {
	random := make([]byte, 12)
	rand.Read(random)
	return Claims{
		Iss: iss, Aud: aud, Sub: "subject-1", Sid: "host-session-1", Jti: base64.RawURLEncoding.EncodeToString(random),
		Iat: now, Exp: now.Add(lifetime),
	}
}

// Option은 서명 직전에 머리글이나 클레임을 바꿔 위조·변형 토큰을 만든다.
type Option func(header, claims map[string]any)

func number(t time.Time) float64 { return float64(t.UnixNano()) / 1e9 }

// Sign은 c를 서명한 컴팩트 JWT를 돌려준다.
func (s *Signer) Sign(c Claims, options ...Option) string {
	header := map[string]any{"alg": s.Alg, "kid": s.KID, "typ": "JWT"}
	claims := map[string]any{"iss": c.Iss, "aud": c.Aud, "sub": c.Sub, "sid": c.Sid, "jti": c.Jti, "iat": number(c.Iat), "exp": number(c.Exp)}
	for _, option := range options {
		option(header, claims)
	}
	return s.assemble(header, claims)
}

func (s *Signer) assemble(header, claims map[string]any) string {
	encode := func(v any) string {
		out, err := json.Marshal(v)
		if err != nil {
			panic(err)
		}
		return base64.RawURLEncoding.EncodeToString(out)
	}
	text := encode(header) + "." + encode(claims)
	alg, _ := header["alg"].(string)
	var signature []byte
	switch alg {
	case "EdDSA":
		signature, _ = s.private.Sign(rand.Reader, []byte(text), crypto.Hash(0))
	case "ES256":
		if key, ok := s.private.(*ecdsa.PrivateKey); ok {
			digest := sha256.Sum256([]byte(text))
			r, sv, err := ecdsa.Sign(rand.Reader, key, digest[:])
			if err != nil {
				panic(err)
			}
			signature = append(r.FillBytes(make([]byte, 32)), sv.FillBytes(make([]byte, 32))...)
		} else {
			signature = make([]byte, 64) // 키 종류가 맞지 않으면 어차피 검증에서 걸린다
		}
	default:
		// alg none, HS256 같은 거절 대상은 서명 칸을 임의 바이트로 채운다.
		signature = []byte("not a real signature")
	}
	if alg == "none" {
		return text + "."
	}
	return text + "." + base64.RawURLEncoding.EncodeToString(signature)
}

// 위조·변형 토큰을 만드는 Option들이다.

// WithHeader는 머리글 한 칸을 바꾼다(nil이면 지운다).
func WithHeader(name string, value any) Option {
	return func(header, _ map[string]any) {
		if value == nil {
			delete(header, name)
		} else {
			header[name] = value
		}
	}
}

// WithClaim은 클레임 한 칸을 바꾼다(nil이면 지운다).
func WithClaim(name string, value any) Option {
	return func(_, claims map[string]any) {
		if value == nil {
			delete(claims, name)
		} else {
			claims[name] = value
		}
	}
}

// HMACLookalike는 HS256 머리글에 공개키 바이트를 비밀로 쓰는 고전적 알고리즘 혼동 공격을 만든다.
// 서명은 공개 JWK의 x를 HMAC 비밀로 쓴다.
func HMACLookalike(c Claims, secret []byte, kid string) string {
	header := map[string]any{"alg": "HS256", "kid": kid, "typ": "JWT"}
	claims := map[string]any{"iss": c.Iss, "aud": c.Aud, "sub": c.Sub, "sid": c.Sid, "jti": c.Jti, "iat": number(c.Iat), "exp": number(c.Exp)}
	encode := func(v any) string {
		out, _ := json.Marshal(v)
		return base64.RawURLEncoding.EncodeToString(out)
	}
	text := encode(header) + "." + encode(claims)
	return text + "." + base64.RawURLEncoding.EncodeToString(hmacSHA256(secret, []byte(text)))
}

// Forge는 다른 키로 서명해 kid만 이 Signer의 것으로 둔 토큰을 만든다(위조 서명).
func (s *Signer) Forge(c Claims) string {
	var other *Signer
	if s.Alg == "ES256" {
		other = NewES256(s.KID)
	} else {
		other = NewEd25519(s.KID)
	}
	return other.Sign(c)
}

// Tamper는 서명을 건드리지 않고 클레임의 sub만 바꾼 토큰을 만든다.
func Tamper(token string) string {
	parts := splitToken(token)
	var claims map[string]any
	payload, _ := base64.RawURLEncoding.DecodeString(parts[1])
	json.Unmarshal(payload, &claims)
	claims["sub"] = "someone-else"
	out, _ := json.Marshal(claims)
	return fmt.Sprintf("%s.%s.%s", parts[0], base64.RawURLEncoding.EncodeToString(out), parts[2])
}

func splitToken(token string) [3]string {
	parts := strings.SplitN(token, ".", 3)
	var out [3]string
	copy(out[:], parts)
	return out
}

func hmacSHA256(secret, data []byte) []byte {
	mac := hmac.New(sha256.New, secret)
	mac.Write(data)
	return mac.Sum(nil)
}
