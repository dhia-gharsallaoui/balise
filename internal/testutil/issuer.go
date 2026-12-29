package testutil

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

const issuerKeyID = "test-key"

// Issuer is a local OpenID Connect issuer: discovery document, key set and signed tokens.
type Issuer struct {
	URL string
	key *rsa.PrivateKey
}

// NewIssuer starts an issuer that lives as long as the test.
func NewIssuer(t *testing.T) *Issuer {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)

	mux := http.NewServeMux()
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	serveJSON := func(path string, body any) {
		mux.HandleFunc("GET "+path, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(body)
		})
	}
	serveJSON("/.well-known/openid-configuration", map[string]any{
		"issuer":                                srv.URL,
		"authorization_endpoint":                srv.URL + "/authorize",
		"token_endpoint":                        srv.URL + "/token",
		"jwks_uri":                              srv.URL + "/keys",
		"id_token_signing_alg_values_supported": []string{"RS256"},
	})
	serveJSON("/keys", map[string]any{"keys": []map[string]string{{
		"kty": "RSA", "use": "sig", "alg": "RS256", "kid": issuerKeyID,
		"n": base64.RawURLEncoding.EncodeToString(key.N.Bytes()),
		"e": base64.RawURLEncoding.EncodeToString(big.NewInt(int64(key.E)).Bytes()),
	}}})
	return &Issuer{URL: srv.URL, key: key}
}

// Claims returns a valid claim set for audience, with overrides applied; a nil override removes the claim.
func (i *Issuer) Claims(audience string, overrides map[string]any) map[string]any {
	now := time.Now()
	claims := map[string]any{
		"iss": i.URL, "aud": audience, "sub": "subject-1",
		"iat": now.Unix(), "nbf": now.Unix(), "exp": now.Add(time.Hour).Unix(),
	}
	for name, value := range overrides {
		if value == nil {
			delete(claims, name)
			continue
		}
		claims[name] = value
	}
	return claims
}

// Sign returns claims as a token signed with the issuer's published key.
func (i *Issuer) Sign(t *testing.T, claims map[string]any) string {
	t.Helper()
	return SignRS256(t, i.key, claims)
}

// SignRS256 signs claims with key, under the key id every Issuer publishes.
func SignRS256(t *testing.T, key *rsa.PrivateKey, claims map[string]any) string {
	t.Helper()
	input := EncodeSegment(t, map[string]string{"alg": "RS256", "typ": "JWT", "kid": issuerKeyID}) +
		"." + EncodeSegment(t, claims)
	digest := sha256.Sum256([]byte(input))
	signature, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, digest[:])
	require.NoError(t, err)
	return input + "." + base64.RawURLEncoding.EncodeToString(signature)
}

// EncodeSegment returns v as one base64url JSON segment of a token.
func EncodeSegment(t *testing.T, v any) string {
	t.Helper()
	raw, err := json.Marshal(v)
	require.NoError(t, err)
	return base64.RawURLEncoding.EncodeToString(raw)
}
