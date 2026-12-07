package admin

import (
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"regexp"
	"strings"
)

// 호스트가 JWT에 서명할 때 쓸 수 있는 알고리즘은 이 둘뿐이다(alg none·HMAC·RSA는 받지 않는다).
const (
	AlgEdDSA = "EdDSA"
	AlgES256 = "ES256"
)

var kidPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`)

// ParsedKey는 검증을 마친 공개키다. JWK는 모양을 정규화한 JSON이고 비밀 성분은 없다.
type ParsedKey struct {
	KID        string
	Algorithm  string
	JWK        string
	Thumbprint string // RFC 7638, SHA-256, base64url
}

// privateMembers는 JWK에 들어 있으면 공개키가 아니라고 판단하는 멤버 이름이다.
var privateMembers = []string{"d", "p", "q", "dp", "dq", "qi", "oth", "k"}

// parsePublicKey는 JWK(JSON) 또는 PEM(SPKI) 문자열을 읽어 EdDSA(Ed25519) 또는 ES256(P-256) 공개키인지 확인한다.
// kid가 비어 있으면 JWK의 kid 멤버를 쓴다. field는 오류가 가리킬 입력 이름이다.
func parsePublicKey(field, input, kid string) (ParsedKey, *Error) {
	text := strings.TrimSpace(input)
	if text == "" {
		return ParsedKey{}, invalid(field, "required", "a public key is required")
	}
	if len(text) > 8192 {
		return ParsedKey{}, invalid(field, "too_long", "the key is too long")
	}
	var key ParsedKey
	var jwkKID string
	var perr *Error
	switch {
	case strings.HasPrefix(text, "{"):
		key, jwkKID, perr = parseJWK(field, text)
	case strings.Contains(text, "-----BEGIN"):
		key, perr = parsePEM(field, text)
	default:
		return ParsedKey{}, invalid(field, "key_format", "the key must be a JWK or a PEM public key")
	}
	if perr != nil {
		return ParsedKey{}, perr
	}
	if kid == "" {
		kid = jwkKID
	} else if jwkKID != "" && jwkKID != kid {
		return ParsedKey{}, invalid("kid", "kid_mismatch", "the key ID differs from the kid inside the JWK")
	}
	if e := checkKID("kid", kid); e != nil {
		return ParsedKey{}, e
	}
	key.KID = kid
	return key, nil
}

func checkKID(field, kid string) *Error {
	if kid == "" {
		return invalid(field, "required", "a key ID is required")
	}
	if !kidPattern.MatchString(kid) {
		return invalid(field, "bad_format", "the key ID may use letters, digits and . _ : - (up to 128 characters)")
	}
	return nil
}

func parseJWK(field, text string) (ParsedKey, string, *Error) {
	var members map[string]any
	if err := json.Unmarshal([]byte(text), &members); err != nil {
		return ParsedKey{}, "", invalid(field, "key_format", "the JWK is not valid JSON")
	}
	for _, name := range privateMembers {
		if _, ok := members[name]; ok {
			return ParsedKey{}, "", invalid(field, "key_private", "this JWK contains private key material; paste only the public key")
		}
	}
	optStr := func(name string) (string, bool) {
		raw, exists := members[name]
		if !exists {
			return "", true
		}
		s, ok := raw.(string)
		return s, ok
	}
	use, ok := optStr("use")
	if !ok {
		return ParsedKey{}, "", invalid(field, "key_format", "the JWK use field must be a string")
	}
	if use != "" && use != "sig" {
		return ParsedKey{}, "", invalid(field, "key_use", "the JWK is not meant for signatures")
	}
	if rawOps, exists := members["key_ops"]; exists {
		ops, ok := rawOps.([]any)
		if !ok {
			return ParsedKey{}, "", invalid(field, "key_format", "the JWK key_ops field must be an array")
		}
		allowed := false
		for _, op := range ops {
			s, ok := op.(string)
			if !ok {
				return ParsedKey{}, "", invalid(field, "key_format", "the JWK key_ops entries must be strings")
			}
			allowed = allowed || s == "verify"
		}
		if !allowed {
			return ParsedKey{}, "", invalid(field, "key_use", "the JWK does not allow verifying signatures")
		}
	}
	kty, okKty := optStr("kty")
	crv, okCrv := optStr("crv")
	rawX, okX := optStr("x")
	rawY, okY := optStr("y")
	alg, okAlg := optStr("alg")
	jwkKID, okKID := optStr("kid")
	if !okKty || !okCrv || !okX || !okY || !okAlg || !okKID {
		return ParsedKey{}, "", invalid(field, "key_format", "JWK string fields must be strings")
	}
	strictB64 := base64.RawURLEncoding.Strict()
	var algorithm, thumbInput, canonX, canonY string
	switch {
	case kty == "OKP" && crv == "Ed25519":
		algorithm = AlgEdDSA
		x, err := strictB64.DecodeString(rawX)
		if err != nil || len(x) != ed25519.PublicKeySize {
			return ParsedKey{}, "", invalid(field, "key_format", "the Ed25519 public key (x) is malformed")
		}
		canonX = base64.RawURLEncoding.EncodeToString(x)
		thumbInput = `{"crv":"Ed25519","kty":"OKP","x":"` + canonX + `"}`
	case kty == "EC" && crv == "P-256":
		algorithm = AlgES256
		x, errX := strictB64.DecodeString(rawX)
		y, errY := strictB64.DecodeString(rawY)
		if errX != nil || errY != nil || len(x) != 32 || len(y) != 32 {
			return ParsedKey{}, "", invalid(field, "key_format", "the P-256 coordinates (x, y) are malformed")
		}
		if _, err := ecdsaPublic(x, y); err != nil {
			return ParsedKey{}, "", invalid(field, "key_format", "the point is not on the P-256 curve")
		}
		canonX = base64.RawURLEncoding.EncodeToString(x)
		canonY = base64.RawURLEncoding.EncodeToString(y)
		thumbInput = `{"crv":"P-256","kty":"EC","x":"` + canonX + `","y":"` + canonY + `"}`
	default:
		return ParsedKey{}, "", invalid(field, "key_algorithm", "only Ed25519 (EdDSA) and P-256 (ES256) keys are accepted")
	}
	if alg != "" && alg != algorithm {
		return ParsedKey{}, "", invalid(field, "key_algorithm", "the JWK declares alg "+alg+", but only "+algorithm+" fits this key type")
	}
	normalized := map[string]string{"kty": kty, "crv": crv, "x": canonX, "alg": algorithm, "use": "sig"}
	if canonY != "" {
		normalized["y"] = canonY
	}
	encoded, err := json.Marshal(normalized)
	if err != nil {
		return ParsedKey{}, "", internal(err)
	}
	sum := sha256.Sum256([]byte(thumbInput))
	return ParsedKey{Algorithm: algorithm, JWK: string(encoded), Thumbprint: base64.RawURLEncoding.EncodeToString(sum[:])}, jwkKID, nil
}

func ecdsaPublic(x, y []byte) (*ecdsa.PublicKey, error) {
	uncompressed := append([]byte{4}, append(append([]byte{}, x...), y...)...)
	// ecdh로 한 번 변환하면 점이 곡선 위에 있는지 검증된다.
	if _, err := ecdh.P256().NewPublicKey(uncompressed); err != nil {
		return nil, err
	}
	return &ecdsa.PublicKey{Curve: elliptic.P256(), X: new(big.Int).SetBytes(x), Y: new(big.Int).SetBytes(y)}, nil
}

func parsePEM(field, text string) (ParsedKey, *Error) {
	block, rest := pem.Decode([]byte(text))
	if block == nil {
		return ParsedKey{}, invalid(field, "key_format", "the PEM block could not be read")
	}
	if strings.Contains(block.Type, "PRIVATE") {
		return ParsedKey{}, invalid(field, "key_private", "this is a private key; paste only the public key")
	}
	if strings.TrimSpace(string(rest)) != "" {
		return ParsedKey{}, invalid(field, "key_format", "paste exactly one PEM block")
	}
	if block.Type != "PUBLIC KEY" {
		return ParsedKey{}, invalid(field, "key_format", "the PEM block must be a PUBLIC KEY (SPKI)")
	}
	parsed, err := x509.ParsePKIXPublicKey(block.Bytes)
	if err != nil {
		return ParsedKey{}, invalid(field, "key_format", "the PEM public key could not be parsed")
	}
	var members map[string]string
	switch pub := parsed.(type) {
	case ed25519.PublicKey:
		x := base64.RawURLEncoding.EncodeToString(pub)
		members = map[string]string{"kty": "OKP", "crv": "Ed25519", "x": x}
	case *ecdsa.PublicKey:
		if pub.Curve != elliptic.P256() {
			return ParsedKey{}, invalid(field, "key_algorithm", "only the P-256 curve is accepted for ES256")
		}
		x := base64.RawURLEncoding.EncodeToString(pub.X.FillBytes(make([]byte, 32)))
		y := base64.RawURLEncoding.EncodeToString(pub.Y.FillBytes(make([]byte, 32)))
		members = map[string]string{"kty": "EC", "crv": "P-256", "x": x, "y": y}
	default:
		return ParsedKey{}, invalid(field, "key_algorithm", "only Ed25519 (EdDSA) and P-256 (ES256) keys are accepted")
	}
	// PEM은 JWK로 바꿔 저장한다. 같은 키는 PEM으로 넣든 JWK로 넣든 같은 지문을 가진다.
	encoded, _ := json.Marshal(members)
	key, _, perr := parseJWK(field, string(encoded))
	return key, perr
}
