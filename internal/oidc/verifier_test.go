package oidc

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/dhia/balise/internal/testutil"
	"github.com/dhia/balise/internal/vault"
)

const testAudience = "api://balise-test"

func newTestVerifier(t *testing.T, issuer *testutil.Issuer) *Verifier {
	t.Helper()
	v, err := NewVerifier(context.Background(), Config{Issuer: issuer.URL, Audience: testAudience})
	require.NoError(t, err)
	return v
}

func TestVerifyReturnsTheIdentityOfAValidToken(t *testing.T) {
	issuer := testutil.NewIssuer(t)
	expiry := time.Now().Add(30 * time.Minute).Truncate(time.Second)
	raw := issuer.Sign(t, issuer.Claims(testAudience, map[string]any{
		"sub": "abc-123", "preferred_username": "Alice@Example.com", "exp": expiry.Unix(),
		"roles": []string{"Balise.Scope.work", "Balise.Scope.client-acme"},
	}))

	id, err := newTestVerifier(t, issuer).Verify(context.Background(), raw)

	require.NoError(t, err)
	require.Equal(t, "abc-123", id.Subject)
	require.Regexp(t, `^alice@example\.com-[0-9a-f]{6}$`, id.Name)
	require.Equal(t, []string{"work", "client-acme"}, id.Scopes)
	require.True(t, expiry.Equal(id.Expiry))
}

func TestVerifyRefusesEveryTokenFault(t *testing.T) {
	issuer := testutil.NewIssuer(t)
	v := newTestVerifier(t, issuer)
	otherKey, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)

	const leak = "do-not-log-me"
	unsigned := testutil.EncodeSegment(t, map[string]string{"alg": "none"}) + "." +
		testutil.EncodeSegment(t, issuer.Claims(testAudience, nil)) + "."
	hmacInput := testutil.EncodeSegment(t, map[string]string{"alg": "HS256", "kid": "test-key"}) + "." +
		testutil.EncodeSegment(t, issuer.Claims(testAudience, nil))
	mac := hmac.New(sha256.New, []byte("guess"))
	mac.Write([]byte(hmacInput))

	valid := strings.Split(issuer.Sign(t, issuer.Claims(testAudience, nil)), ".")
	tampered := valid[0] + "." + testutil.EncodeSegment(t, issuer.Claims(testAudience, map[string]any{"sub": leak})) + "." + valid[2]

	cases := map[string]struct{ raw, reason string }{
		"wrong issuer":      {issuer.Sign(t, issuer.Claims(testAudience, map[string]any{"iss": "https://" + leak})), "wrong issuer"},
		"wrong audience":    {issuer.Sign(t, issuer.Claims(leak, nil)), "wrong audience"},
		"no audience":       {issuer.Sign(t, issuer.Claims(testAudience, map[string]any{"aud": nil})), "wrong audience"},
		"expired":           {issuer.Sign(t, issuer.Claims(testAudience, map[string]any{"exp": time.Now().Add(-time.Minute).Unix()})), "expired"},
		"no expiry":         {issuer.Sign(t, issuer.Claims(testAudience, map[string]any{"exp": nil})), "expired"},
		"not valid yet":     {issuer.Sign(t, issuer.Claims(testAudience, map[string]any{"nbf": time.Now().Add(time.Hour).Unix()})), "not valid yet"},
		"no subject":        {issuer.Sign(t, issuer.Claims(testAudience, map[string]any{"sub": nil})), "no subject"},
		"unknown key":       {testutil.SignRS256(t, otherKey, issuer.Claims(testAudience, nil)), "signature not accepted"},
		"tampered payload":  {tampered, "signature not accepted"},
		"alg none":          {unsigned, "malformed"},
		"symmetric alg":     {hmacInput + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil)), "malformed"},
		"three-part gibber": {"a.b.c", "malformed"},
		"empty parts":       {"..", "malformed"},
		"empty":             {"", "malformed"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			id, err := v.Verify(context.Background(), tc.raw)
			require.Nil(t, id)
			require.ErrorIs(t, err, ErrInvalid)
			require.Equal(t, "invalid token: "+tc.reason, err.Error())
			require.NotContains(t, err.Error(), leak)
		})
	}
}

func TestVerifyReportsUnreachableKeysAsAnInvalidToken(t *testing.T) {
	mux := http.NewServeMux()
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"issuer":"` + srv.URL + `","jwks_uri":"` + srv.URL + `/missing"}`))
	})
	v, err := NewVerifier(context.Background(), Config{Issuer: srv.URL, Audience: testAudience})
	require.NoError(t, err)

	issuer := testutil.NewIssuer(t)
	_, err = v.Verify(context.Background(), issuer.Sign(t, issuer.Claims(testAudience, nil)))
	require.ErrorIs(t, err, ErrInvalid)
	require.Contains(t, err.Error(), "issuer keys unavailable")
}

func TestVerifyReadsScopesFromTheConfiguredClaim(t *testing.T) {
	issuer := testutil.NewIssuer(t)
	cases := map[string]struct {
		claim any
		want  []string
	}{
		"array":                 {[]string{"Balise.Scope.work"}, []string{"work"}},
		"space separated":       {"Balise.Scope.work openid Balise.Scope.home", []string{"work", "home"}},
		"no prefix ignored":     {[]string{"work", "Admin", "Balise.Scope.home"}, []string{"home"}},
		"unsafe entry dropped":  {[]string{"Balise.Scope.a/b", "Balise.Scope...", "Balise.Scope.", "Balise.Scope..git", "Balise.Scope.ok"}, []string{"ok"}},
		"non-strings ignored":   {[]any{1, nil, "Balise.Scope.work"}, []string{"work"}},
		"wrong type":            {42, nil},
		"absent":                {nil, nil},
		"prefix case sensitive": {[]string{"balise.scope.work"}, nil},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			raw := issuer.Sign(t, issuer.Claims(testAudience, map[string]any{"roles": tc.claim}))
			id, err := newTestVerifier(t, issuer).Verify(context.Background(), raw)
			require.NoError(t, err)
			require.Equal(t, tc.want, id.Scopes)
		})
	}

	v, err := NewVerifier(context.Background(), Config{
		Issuer: issuer.URL, Audience: testAudience, ScopesClaim: "groups", ScopePrefix: "kb-", NameClaims: []string{"nick"},
	})
	require.NoError(t, err)
	id, err := v.Verify(context.Background(), issuer.Sign(t, issuer.Claims(testAudience, map[string]any{
		"groups": []string{"kb-work"}, "roles": []string{"Balise.Scope.home"}, "nick": "bob", "email": "x@y",
	})))
	require.NoError(t, err)
	require.Equal(t, []string{"work"}, id.Scopes)
	require.Regexp(t, `^bob-[0-9a-f]{6}$`, id.Name)
}

func TestVerifyNamesTheCallerByTheFirstUsableClaim(t *testing.T) {
	issuer := testutil.NewIssuer(t)
	cases := map[string]struct {
		claims map[string]any
		want   string
	}{
		"username first":        {map[string]any{"preferred_username": "alice", "email": "a@b"}, "alice"},
		"empty is skipped":      {map[string]any{"preferred_username": "", "email": "a@b"}, "a@b"},
		"non-string is skipped": {map[string]any{"preferred_username": 7, "azp": "job"}, "job"},
		"falls back to subject": {nil, "subject-1"},
		"sanitised":             {map[string]any{"preferred_username": "Alice Smith <a:b>"}, "alice-smith--a-b-"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			id, err := newTestVerifier(t, issuer).Verify(context.Background(), issuer.Sign(t, issuer.Claims(testAudience, tc.claims)))
			require.NoError(t, err)
			require.Equal(t, tc.want+nameSuffix(issuer.URL, "subject-1"), id.Name)
			require.False(t, strings.ContainsAny(id.Name, ":<> "))
		})
	}
}

func TestSanitizeNameIsAlwaysASafeSegment(t *testing.T) {
	cases := map[string]string{
		"alice": "alice", "A.B@C": "a.b@c", "": "unknown", ".": "unknown", "..": "unknown",
		"../../etc": "---..-etc", ".git": "-git", "..a": "--a", strings.Repeat("a", 500): strings.Repeat("a", 200), "a\x00b\nc": "a-b-c", "é": "-", "a:b": "a-b",
	}
	for in, want := range cases {
		got := SanitizeName(in)
		require.Equal(t, want, got, "input %q", in)
		require.NoError(t, vault.ValidateSegment(got))
	}
}

func TestNewVerifierRefusesAnIncompleteConfigWithoutCallingTheIssuer(t *testing.T) {
	called := false
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true }))
	t.Cleanup(srv.Close)

	_, err := NewVerifier(context.Background(), Config{Audience: testAudience})
	require.ErrorContains(t, err, "issuer")
	_, err = NewVerifier(context.Background(), Config{Issuer: srv.URL})
	require.ErrorContains(t, err, "audience")
	require.False(t, called)
}

func TestNewVerifierFailsWhenTheIssuerIsUnreachable(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	srv.Close()
	_, err := NewVerifier(context.Background(), Config{Issuer: srv.URL, Audience: testAudience})
	require.Error(t, err)
}

func TestVerifierSurvivesTheEndOfItsConstructionContext(t *testing.T) {
	issuer := testutil.NewIssuer(t)
	ctx, cancel := context.WithCancel(context.Background())
	v, err := NewVerifier(ctx, Config{Issuer: issuer.URL, Audience: testAudience})
	require.NoError(t, err)
	cancel()
	_, err = v.Verify(context.Background(), issuer.Sign(t, issuer.Claims(testAudience, nil)))
	require.NoError(t, err)
}

func TestEndpointsComeFromDiscovery(t *testing.T) {
	issuer := testutil.NewIssuer(t)
	authorizationURL, tokenURL := newTestVerifier(t, issuer).Endpoints()
	require.Equal(t, issuer.URL+"/authorize", authorizationURL)
	require.Equal(t, issuer.URL+"/token", tokenURL)
}

func TestLooksLikeJWT(t *testing.T) {
	for raw, want := range map[string]bool{"a.b.c": true, "..": true, "abc": false, "a.b": false, "a.b.c.d": false, "": false} {
		require.Equal(t, want, LooksLikeJWT(raw), "input %q", raw)
	}
}

func TestCallerNamesAreUniquePerSubject(t *testing.T) {
	issuer := testutil.NewIssuer(t)
	v := newTestVerifier(t, issuer)
	nameOf := func(subject, username string) string {
		id, err := v.Verify(context.Background(), issuer.Sign(t, issuer.Claims(testAudience, map[string]any{
			"sub": subject, "preferred_username": username,
		})))
		require.NoError(t, err)
		require.NoError(t, vault.ValidateSegment(id.Name))
		return id.Name
	}
	require.NotEqual(t, nameOf("one", "alice"), nameOf("two", "alice"))
	require.Equal(t, nameOf("one", "alice"), nameOf("one", "alice"))
	require.False(t, strings.HasPrefix(nameOf("one", ".git"), "."))
	require.Len(t, nameOf("one", strings.Repeat("a", 500)), 207)
}

func TestRequireSecureURL(t *testing.T) {
	for raw, ok := range map[string]bool{
		"https://issuer.example": true, "http://localhost:1/x": true, "http://127.0.0.1": true, "http://[::1]:1": true,
		"http://issuer.example": false, "http://localhost.evil.example": false, "ftp://localhost": false,
		"issuer.example": false, "https://": false, "": false,
	} {
		require.Equal(t, ok, RequireSecureURL(raw) == nil, "input %q", raw)
	}
}

func TestNewVerifierRefusesInsecureURLs(t *testing.T) {
	_, err := NewVerifier(context.Background(), Config{Issuer: "http://issuer.example", Audience: testAudience})
	require.ErrorContains(t, err, "issuer must be https://")

	for _, field := range []string{"jwks_uri", "authorization_endpoint", "token_endpoint"} {
		t.Run(field, func(t *testing.T) {
			srv := discoveryServer(t, func(url string) (int, string, string) {
				doc := map[string]string{"issuer": url, "jwks_uri": url + "/k", "authorization_endpoint": url + "/a", "token_endpoint": url + "/t"}
				doc[field] = "http://remote.example/x"
				raw, err := json.Marshal(doc)
				require.NoError(t, err)
				return http.StatusOK, "application/json", string(raw)
			})
			_, err := NewVerifier(context.Background(), Config{Issuer: srv, Audience: testAudience})
			require.ErrorContains(t, err, field+" must be https://")
		})
	}
}

func discoveryServer(t *testing.T, answer func(url string) (status int, contentType, body string)) string {
	t.Helper()
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		status, contentType, body := answer(srv.URL)
		w.Header().Set("Content-Type", contentType)
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func TestIssuerClientRefusesADowngradeRedirect(t *testing.T) {
	plain := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("the redirect was followed") }))
	t.Cleanup(plain.Close)
	secure := httptest.NewTLSServer(http.RedirectHandler(plain.URL, http.StatusFound))
	t.Cleanup(secure.Close)

	client := newIssuerClient(secure.Client().Transport)
	resp, err := client.Get(secure.URL)
	if resp != nil {
		_ = resp.Body.Close()
	}
	require.ErrorContains(t, err, "redirect")
}

func TestDiscoveryFailureNamesTheIssuerAndTrimsTheBody(t *testing.T) {
	url := discoveryServer(t, func(string) (int, string, string) {
		return http.StatusBadGateway, "text/html", "<html>\n\n  bad\tgateway " + strings.Repeat("x", 5000)
	})
	_, err := NewVerifier(context.Background(), Config{Issuer: url, Audience: testAudience})
	require.ErrorContains(t, err, url)
	const start = "<html> bad gateway "
	require.True(t, strings.HasSuffix(err.Error(), ": "+start+strings.Repeat("x", 200-len(start))), err.Error())
}
