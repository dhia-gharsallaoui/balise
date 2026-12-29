package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/require"

	"github.com/dhia/balise/internal/testutil"
)

func TestOIDCSettingsValidation(t *testing.T) {
	front := oidcSettings{
		issuer: "https://issuer.example", audience: "aud", front: true,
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
		"public URL without scheme": {with(func(s *oidcSettings) { s.publicURL = "kb.example" }), "BALISE_PUBLIC_URL"},
		"bad public URL, no front":  {with(func(s *oidcSettings) { s.front, s.publicURL = false, "http://kb.example" }), "BALISE_PUBLIC_URL"},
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
	require.True(t, s.front)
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
		issuer: issuer.URL, audience: "aud", front: true, clientID: "c", scope: "s", publicURL: "https://kb.example",
	}.mount(context.Background(), fronted)
	require.NoError(t, err)
	rec := httptest.NewRecorder()
	fronted.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, metadata[0], nil))
	require.Contains(t, rec.Body.String(), `"authorization_servers":["https://kb.example"]`)
	require.Equal(t, http.StatusOK, statusOf(fronted, http.MethodGet, serverMetadata))
}
