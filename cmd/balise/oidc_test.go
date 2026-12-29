package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/require"

	"github.com/dhia/balise/internal/mcp"
	"github.com/dhia/balise/internal/testutil"
	"github.com/dhia/balise/internal/webui"
)

func TestOIDCSettingsValidation(t *testing.T) {
	front := oidcSettings{
		issuer: "https://issuer.example", audience: "aud", front: "true",
		clientID: "client", scope: "api", publicURL: "https://kb.example",
	}
	with := func(change func(*oidcSettings)) oidcSettings {
		s := front
		change(&s)
		return s
	}
	cases := map[string]struct {
		settings oidcSettings
		missing  string
	}{
		"off":                       {oidcSettings{}, ""},
		"complete with front":       {front, ""},
		"validation only":           {oidcSettings{issuer: "https://i", audience: "aud"}, ""},
		"no audience":               {with(func(s *oidcSettings) { s.audience = "" }), "BALISE_OIDC_AUDIENCE"},
		"front without issuer":      {with(func(s *oidcSettings) { s.issuer = "" }), "BALISE_OIDC_ISSUER"},
		"front without client":      {with(func(s *oidcSettings) { s.clientID = "" }), "BALISE_OIDC_CLIENT_ID"},
		"front without scope":       {with(func(s *oidcSettings) { s.scope = "" }), "BALISE_OIDC_SCOPE"},
		"front without public URL":  {with(func(s *oidcSettings) { s.publicURL = "" }), "BALISE_PUBLIC_URL"},
		"plain http public URL":     {with(func(s *oidcSettings) { s.publicURL = "http://kb.example" }), "BALISE_PUBLIC_URL"},
		"loopback http public URL":  {with(func(s *oidcSettings) { s.publicURL = "http://localhost:8080" }), ""},
		"loopback ip public URL":    {with(func(s *oidcSettings) { s.publicURL = "http://127.0.0.1:8080/" }), ""},
		"other scheme":              {with(func(s *oidcSettings) { s.publicURL = "ftp://localhost" }), "BALISE_PUBLIC_URL"},
		"no host":                   {with(func(s *oidcSettings) { s.publicURL = "https://" }), "BALISE_PUBLIC_URL"},
		"public URL with a path":    {with(func(s *oidcSettings) { s.publicURL = "https://kb.example/kb" }), "BALISE_PUBLIC_URL"},
		"public URL with a query":   {with(func(s *oidcSettings) { s.publicURL = "https://kb.example?x=1" }), "BALISE_PUBLIC_URL"},
		"public URL, empty query":   {with(func(s *oidcSettings) { s.publicURL = "https://kb.example?" }), "BALISE_PUBLIC_URL"},
		"public URL, empty hash":    {with(func(s *oidcSettings) { s.publicURL = "https://kb.example/#" }), "BALISE_PUBLIC_URL"},
		"plain http issuer":         {with(func(s *oidcSettings) { s.issuer = "http://issuer.example" }), "BALISE_OIDC_ISSUER"},
		"loopback http issuer":      {with(func(s *oidcSettings) { s.issuer = "http://127.0.0.1:9" }), ""},
		"audience is the client":    {with(func(s *oidcSettings) { s.audience = s.clientID }), "BALISE_OIDC_AUDIENCE"},
		"same id without the front": {with(func(s *oidcSettings) { s.audience, s.front = s.clientID, "0" }), ""},
		"rate limit":                {with(func(s *oidcSettings) { s.rateLimit = "600" }), ""},
		"rate limit lowest":         {with(func(s *oidcSettings) { s.rateLimit = "1" }), ""},
		"rate limit highest":        {with(func(s *oidcSettings) { s.rateLimit = "100000" }), ""},
		"rate limit zero":           {with(func(s *oidcSettings) { s.rateLimit = "0" }), "BALISE_OIDC_RATE_LIMIT"},
		"rate limit negative":       {with(func(s *oidcSettings) { s.rateLimit = "-5" }), "BALISE_OIDC_RATE_LIMIT"},
		"rate limit not a number":   {with(func(s *oidcSettings) { s.rateLimit = "many" }), "BALISE_OIDC_RATE_LIMIT"},
		"rate limit fraction":       {with(func(s *oidcSettings) { s.rateLimit = "1.5" }), "BALISE_OIDC_RATE_LIMIT"},
		"rate limit too large":      {with(func(s *oidcSettings) { s.rateLimit = "100001" }), "BALISE_OIDC_RATE_LIMIT"},
		"rate limit without front":  {with(func(s *oidcSettings) { s.front, s.rateLimit = "", "many" }), ""},
		"front spelled 1":           {with(func(s *oidcSettings) { s.front = "1" }), ""},
		"front spelled yes":         {with(func(s *oidcSettings) { s.front = "yes" }), "BALISE_OIDC_FRONT"},
		"front spelled TRUE":        {oidcSettings{front: "TRUE"}, "BALISE_OIDC_FRONT"},
		"public URL without scheme": {with(func(s *oidcSettings) { s.publicURL = "kb.example" }), "BALISE_PUBLIC_URL"},
		"bad public URL, no front":  {with(func(s *oidcSettings) { s.front, s.publicURL = "", "http://kb.example" }), "BALISE_PUBLIC_URL"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			err := tc.settings.validate()
			if tc.missing == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, tc.missing)
			require.NotContains(t, err.Error(), "\n")
		})
	}
}

func TestOIDCFlagsReadTheEnvironment(t *testing.T) {
	t.Setenv("BALISE_OIDC_ISSUER", "https://issuer.example")
	t.Setenv("BALISE_OIDC_AUDIENCE", "aud")
	t.Setenv("BALISE_OIDC_NAME_CLAIMS", "nick, sub")
	t.Setenv("BALISE_OIDC_FRONT", "1")
	cmd := &cobra.Command{}
	s := addOIDCFlags(cmd)
	require.NoError(t, cmd.ParseFlags([]string{"--oidc-audience", "from-flag"}))
	require.Equal(t, "https://issuer.example", s.issuer)
	require.Equal(t, "from-flag", s.audience)
	require.True(t, s.frontOn())
	require.NoError(t, cmd.ParseFlags([]string{"--oidc-front=0"}))
	require.False(t, s.frontOn())
	require.NoError(t, cmd.ParseFlags([]string{"--oidc-front"}))
	require.True(t, s.frontOn())
	require.Equal(t, []string{"nick", "sub"}, s.nameClaimList())
}

func statusOf(h http.Handler, method, path string) int {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(method, path, nil))
	return rec.Code
}

func TestMountOIDCAddsRoutesOnlyWhenOn(t *testing.T) {
	issuer := testutil.NewIssuer(t)
	metadata := []string{"/.well-known/oauth-protected-resource", "/.well-known/oauth-protected-resource/mcp"}
	const serverMetadata = "/.well-known/oauth-authorization-server"

	off := http.NewServeMux()
	opts, err := oidcSettings{}.mount(context.Background(), off)
	require.NoError(t, err)
	require.Empty(t, opts)
	for _, path := range append([]string{serverMetadata, "/oauth/authorize"}, metadata...) {
		require.Equal(t, http.StatusNotFound, statusOf(off, http.MethodGet, path), path)
	}
	require.Equal(t, http.StatusNotFound, statusOf(off, http.MethodPost, "/oauth/token"))
	require.Equal(t, http.StatusNotFound, statusOf(off, http.MethodPost, "/oauth/register"))

	validateOnly := http.NewServeMux()
	opts, err = oidcSettings{issuer: issuer.URL, audience: "aud", publicURL: "https://kb.example/"}.mount(context.Background(), validateOnly)
	require.NoError(t, err)
	require.Len(t, opts, 1)
	for _, path := range metadata {
		rec := httptest.NewRecorder()
		validateOnly.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		require.JSONEq(t, `{"resource":"https://kb.example/mcp","authorization_servers":["`+issuer.URL+`"],"bearer_methods_supported":["header"]}`, rec.Body.String())
	}
	require.Equal(t, http.StatusNotFound, statusOf(validateOnly, http.MethodGet, serverMetadata))

	noPublicURL := http.NewServeMux()
	opts, err = oidcSettings{issuer: issuer.URL, audience: "aud"}.mount(context.Background(), noPublicURL)
	require.NoError(t, err)
	require.Len(t, opts, 1)
	require.Equal(t, http.StatusNotFound, statusOf(noPublicURL, http.MethodGet, metadata[0]))

	fronted := http.NewServeMux()
	_, err = oidcSettings{
		issuer: issuer.URL, audience: "aud", front: "true", clientID: "c", scope: "s", publicURL: "https://kb.example",
	}.mount(context.Background(), fronted)
	require.NoError(t, err)
	rec := httptest.NewRecorder()
	fronted.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, metadata[0], nil))
	require.Contains(t, rec.Body.String(), `"authorization_servers":["https://kb.example"]`)
	require.Equal(t, http.StatusOK, statusOf(fronted, http.MethodGet, serverMetadata))
}

func TestMountedHandlerPointsAtTheConfiguredMetadata(t *testing.T) {
	issuer := testutil.NewIssuer(t)
	opts, err := oidcSettings{issuer: issuer.URL, audience: "aud", publicURL: "https://kb.example"}.mount(context.Background(), http.NewServeMux())
	require.NoError(t, err)
	rec := httptest.NewRecorder()
	mcp.NewHandler(nil, nil, nil, nil, 0, nil, opts...).ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/mcp", nil))
	require.Equal(t, http.StatusUnauthorized, rec.Code)
	require.Equal(t, `Bearer resource_metadata="https://kb.example/.well-known/oauth-protected-resource/mcp"`, rec.Header().Get("WWW-Authenticate"))
}

func TestOIDCRoutesBesideTheWebUI(t *testing.T) {
	const index = "<html>the index</html>"
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "index.html"), []byte(index), 0o644))
	ui, err := webui.Handler(dir)
	require.NoError(t, err)
	issuer := testutil.NewIssuer(t)
	get := func(h http.Handler, path string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		return rec
	}
	const resource, server = "/.well-known/oauth-protected-resource", "/.well-known/oauth-authorization-server"
	const unserved = "/.well-known/openid-configuration"

	validateOnly := oidcSettings{issuer: issuer.URL, audience: "aud", publicURL: "https://kb.example"}
	fronted := validateOnly
	fronted.front, fronted.clientID, fronted.scope = "true", "client", "api"
	for name, tc := range map[string]struct {
		settings oidcSettings
		served   []string
		missing  []string
	}{
		"validation only": {validateOnly, []string{resource, resource + "/mcp"}, []string{server, unserved}},
		"with the front":  {fronted, []string{resource, resource + "/mcp", server}, []string{unserved}},
	} {
		t.Run(name, func(t *testing.T) {
			mux := http.NewServeMux()
			mux.Handle("/", ui)
			_, err := tc.settings.mount(context.Background(), mux)
			require.NoError(t, err)
			for _, path := range tc.served {
				rec := get(mux, path)
				require.Equal(t, http.StatusOK, rec.Code, path)
				require.True(t, json.Valid(rec.Body.Bytes()), path)
			}
			for _, path := range tc.missing {
				rec := get(mux, path)
				require.Equal(t, http.StatusNotFound, rec.Code, path)
				require.NotContains(t, rec.Body.String(), index)
			}
			require.Equal(t, index, get(mux, "/").Body.String())
		})
	}

	off := http.NewServeMux()
	off.Handle("/", ui)
	_, err = oidcSettings{}.mount(context.Background(), off)
	require.NoError(t, err)
	for _, path := range []string{"/", resource, resource + "/mcp", server, unserved, "/oauth/authorize"} {
		want, got := get(ui, path), get(off, path)
		require.Equal(t, http.StatusOK, got.Code, path)
		require.Equal(t, index, got.Body.String(), path)
		require.Equal(t, want.Header(), got.Header(), path)
	}
}

func TestOIDCRateLimitReachesTheFront(t *testing.T) {
	register := func(mux http.Handler) int {
		rec := httptest.NewRecorder()
		body := strings.NewReader(`{"redirect_uris":["http://localhost:1/cb"]}`)
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/oauth/register", body))
		return rec.Code
	}
	t.Setenv("BALISE_OIDC_RATE_LIMIT", "2")
	s := addOIDCFlags(&cobra.Command{})
	s.issuer, s.audience, s.front = testutil.NewIssuer(t).URL, "aud", "true"
	s.clientID, s.scope, s.publicURL = "client", "api", "https://kb.example"
	require.NoError(t, s.validate())
	mux := http.NewServeMux()
	_, err := s.mount(context.Background(), mux)
	require.NoError(t, err)
	require.Equal(t, http.StatusCreated, register(mux))
	require.Equal(t, http.StatusCreated, register(mux))
	require.Equal(t, http.StatusTooManyRequests, register(mux))

	t.Setenv("BALISE_OIDC_RATE_LIMIT", "")
	require.Equal(t, "30", addOIDCFlags(&cobra.Command{}).rateLimit)
}
