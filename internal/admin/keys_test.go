package admin

import (
	"strings"
	"testing"
)

func TestParsePublicKeyAcceptsEdDSAAndES256(t *testing.T) {
	ed, e := parsePublicKey("publicKey", edJWK(t, map[string]any{"kid": "ed-1"}), "")
	mustOK(t, e)
	if ed.Algorithm != AlgEdDSA || ed.KID != "ed-1" || ed.Thumbprint == "" {
		t.Fatalf("ed key = %+v", ed)
	}
	es, e := parsePublicKey("publicKey", esJWK(t, nil), "es-1")
	mustOK(t, e)
	if es.Algorithm != AlgES256 || es.KID != "es-1" {
		t.Fatalf("es key = %+v", es)
	}
	for _, jwk := range []string{ed.JWK, es.JWK} {
		for _, secret := range privateMembers {
			if strings.Contains(jwk, `"`+secret+`":`) {
				t.Errorf("normalized JWK %s holds %q", jwk, secret)
			}
		}
	}
}

func TestParsePublicKeyAcceptsPEMAndGivesTheSameThumbprintAsJWK(t *testing.T) {
	key, e := parsePublicKey("publicKey", edPEM(t), "from-pem")
	mustOK(t, e)
	if key.Algorithm != AlgEdDSA || !strings.Contains(key.JWK, `"Ed25519"`) {
		t.Fatalf("pem key = %+v", key)
	}
	// 같은 점을 JWK로 넣으면 지문이 같다.
	again, e := parsePublicKey("publicKey", key.JWK, "same-key")
	mustOK(t, e)
	if again.Thumbprint != key.Thumbprint {
		t.Fatalf("thumbprints differ: %s vs %s", again.Thumbprint, key.Thumbprint)
	}
}

func TestParsePublicKeyRejections(t *testing.T) {
	ed := edJWK(t, nil)
	cases := []struct {
		name, input, kid, reason string
	}{
		{"empty", "  ", "k", "required"},
		{"not a key", "hello", "k", "key_format"},
		{"bad json", "{not json", "k", "key_format"},
		{"private ed25519", strings.Replace(ed, `"kty"`, `"d":"AAAA","kty"`, 1), "k", "key_private"},
		{"private ec", esJWK(t, map[string]any{"d": "AAAA"}), "k", "key_private"},
		{"symmetric", `{"kty":"oct","k":"AAAA"}`, "k", "key_private"},
		{"rsa", `{"kty":"RSA","n":"AQAB","e":"AQAB"}`, "k", "key_algorithm"},
		{"p384", `{"kty":"EC","crv":"P-384","x":"AAAA","y":"AAAA"}`, "k", "key_algorithm"},
		{"alg mismatch", edJWK(t, map[string]any{"alg": "ES256"}), "k", "key_algorithm"},
		{"alg none", edJWK(t, map[string]any{"alg": "none"}), "k", "key_algorithm"},
		{"short x", `{"kty":"OKP","crv":"Ed25519","x":"AAAA"}`, "k", "key_format"},
		{"point off curve", `{"kty":"EC","crv":"P-256","x":"` + strings.Repeat("A", 43) + `","y":"` + strings.Repeat("A", 43) + `"}`, "k", "key_format"},
		{"use enc", edJWK(t, map[string]any{"use": "enc"}), "k", "key_use"},
		{"key_ops sign only", edJWK(t, map[string]any{"key_ops": []string{"sign"}}), "k", "key_use"},
		{"kid mismatch", edJWK(t, map[string]any{"kid": "one"}), "two", "kid_mismatch"},
		{"no kid", ed, "", "required"},
		{"bad kid", ed, "has space", "bad_format"},
		{"private pem", "-----BEGIN PRIVATE KEY-----\nAAAA\n-----END PRIVATE KEY-----", "k", "key_private"},
		{"garbage pem", "-----BEGIN PUBLIC KEY-----\nAAAA\n-----END PUBLIC KEY-----", "k", "key_format"},
		{"too long", strings.Repeat("a", 9000), "k", "too_long"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, e := parsePublicKey("publicKey", c.input, c.kid)
			mustFailWith(t, e, 422, "invalid_value", c.reason)
		})
	}
}
