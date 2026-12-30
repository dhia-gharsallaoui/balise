package mcp

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	sdkauth "github.com/modelcontextprotocol/go-sdk/auth"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"

	"github.com/dhia/balise/internal/oidc"
	"github.com/dhia/balise/internal/store"
)

const (
	testMetadataURL = "https://kb.example/.well-known/oauth-protected-resource/mcp"
	goodJWT         = "good.jwt.token"
	otherJWT        = "other.jwt.token"
	noScopeJWT      = "noscope.jwt.token"
	testChallenge   = `Bearer resource_metadata="` + testMetadataURL + `"`
	checkerSecret   = "checker-internal-detail"
)

type fakeChecker struct{}

func (fakeChecker) Verify(_ context.Context, raw string) (*oidc.Identity, error) {
	id := oidc.Identity{Subject: "sub-1", Name: "alice@example.com", Expiry: time.Now().Add(time.Hour)}
	switch raw {
	case goodJWT:
		id.Scopes = []string{"work"}
		return &id, nil
	case otherJWT:
		id.Subject, id.Scopes = "sub-2", []string{"work"}
		return &id, nil
	case noScopeJWT:
		return &id, nil
	default:
		return nil, errors.New(checkerSecret)
	}
}

func oidcServer(t *testing.T, d *deps, ratePerMinute int) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(NewHandler(d.pool, d.pages, d.order, d.types, ratePerMinute, nil, WithOIDC(fakeChecker{}, testMetadataURL)))
	t.Cleanup(srv.Close)
	return srv
}

func postMCP(t *testing.T, url, authorization string) (*http.Response, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, url, http.NoBody)
	require.NoError(t, err)
	if authorization != "" {
		req.Header.Set("Authorization", authorization)
	}
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return resp, string(body)
}

func connect(t *testing.T, url, raw string) *sdk.ClientSession {
	t.Helper()
	client := sdk.NewClient(&sdk.Implementation{Name: "test-client", Version: "0.0.1"}, nil)
	session, err := client.Connect(context.Background(), &sdk.StreamableClientTransport{
		Endpoint: url, HTTPClient: &http.Client{Transport: authRoundTripper{token: raw, next: http.DefaultTransport}},
	}, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = session.Close() })
	return session
}

func resultText(t *testing.T, result *sdk.CallToolResult) string {
	t.Helper()
	var sb strings.Builder
	for _, content := range result.Content {
		text, ok := content.(*sdk.TextContent)
		require.True(t, ok)
		sb.WriteString(text.Text)
	}
	return sb.String()
}

func TestWithoutOIDCTheUnauthorizedAnswerIsUnchanged(t *testing.T) {
	d := newTestDeps(t)
	srv := httptest.NewServer(NewHandler(d.pool, d.pages, d.order, d.types, 0, nil))
	t.Cleanup(srv.Close)

	for _, authorization := range []string{"", "Bearer unknown", "Bearer " + goodJWT} {
		resp, body := postMCP(t, srv.URL, authorization)
		require.Equal(t, http.StatusUnauthorized, resp.StatusCode)
		require.Equal(t, "unauthorized\n", body)
		require.Empty(t, resp.Header.Values("WWW-Authenticate"))
	}
}

func TestOIDCMissingBearerPointsAtTheMetadata(t *testing.T) {
	resp, _ := postMCP(t, oidcServer(t, newTestDeps(t), 0).URL, "")
	require.Equal(t, http.StatusUnauthorized, resp.StatusCode)
	require.Equal(t, []string{testChallenge}, resp.Header.Values("WWW-Authenticate"))
}

func TestOIDCFaultsAnswerAFixed401(t *testing.T) {
	srv := oidcServer(t, newTestDeps(t), 0)
	for _, raw := range []string{"bad.jwt.token", "..", "a.b.c", "unknown-static", "a.b.c.d"} {
		resp, body := postMCP(t, srv.URL, "Bearer "+raw)
		require.Equal(t, http.StatusUnauthorized, resp.StatusCode, "bearer %q", raw)
		require.Equal(t, "invalid token\n", body)
		require.NotContains(t, body, checkerSecret)
		require.Equal(t, []string{testChallenge}, resp.Header.Values("WWW-Authenticate"))
	}
}

func TestOIDCIdentityWithoutScopesIsForbidden(t *testing.T) {
	resp, body := postMCP(t, oidcServer(t, newTestDeps(t), 0).URL, "Bearer "+noScopeJWT)
	require.Equal(t, http.StatusForbidden, resp.StatusCode)
	require.Equal(t, "no scope assigned\n", body)
	require.Equal(t, []string{testChallenge}, resp.Header.Values("WWW-Authenticate"))
}

func TestOIDCIdentitySearchesOnlyItsOwnScopes(t *testing.T) {
	d := newTestDeps(t)
	seedPage(t, d.pool, "work", "mine", "the turbine spins clockwise")
	seedPage(t, d.pool, "client-acme", "theirs", "the turbine spins backwards")
	session := connect(t, oidcServer(t, d, 0).URL, goodJWT)

	result, err := session.CallTool(context.Background(), &sdk.CallToolParams{Name: "search", Arguments: map[string]any{"query": "turbine"}})
	require.NoError(t, err)
	require.False(t, result.IsError)
	text := resultText(t, result)
	require.Contains(t, text, "clockwise")
	require.NotContains(t, text, "backwards")

	result, err = session.CallTool(context.Background(), &sdk.CallToolParams{
		Name: "search", Arguments: map[string]any{"query": "turbine", "scope": "client-acme"},
	})
	require.NoError(t, err)
	require.NotContains(t, resultText(t, result), "backwards")
}

func TestOIDCIdentityRemembersUnderItsNameAndIsAuditedBySubject(t *testing.T) {
	d := newTestDeps(t)
	session := connect(t, oidcServer(t, d, 0).URL, goodJWT)

	result, err := session.CallTool(context.Background(), &sdk.CallToolParams{
		Name: "remember", Arguments: map[string]any{"text": "a note", "scope": "work"},
	})
	require.NoError(t, err)
	require.False(t, result.IsError)

	files, err := d.pages.List("")
	require.NoError(t, err)
	require.Len(t, files, 1)
	require.True(t, strings.HasPrefix(files[0], "work/memory/alice@example.com/"), files[0])

	var tokenID string
	require.NoError(t, d.pool.QueryRow(context.Background(), `select token_id from audit_log where tool = $1`, "remember").Scan(&tokenID))
	require.Equal(t, "oidc:sub-1", tokenID)
}

func TestStaticTokenStillWorksWithOIDCAndRevocationIsImmediate(t *testing.T) {
	d := newTestDeps(t)
	raw := mintToken(t, d.pool, "static-agent", []string{"work"}, []string{"read"})
	srv := oidcServer(t, d, 0)
	session := connect(t, srv.URL, raw)

	params := &sdk.CallToolParams{Name: "search", Arguments: map[string]any{"query": "anything"}}
	result, err := session.CallTool(context.Background(), params)
	require.NoError(t, err)
	require.False(t, result.IsError)

	require.NoError(t, store.RevokeToken(context.Background(), d.pool, "static-agent"))
	_, err = session.CallTool(context.Background(), params)
	require.Error(t, err)
	resp, _ := postMCP(t, srv.URL, "Bearer "+raw)
	require.Equal(t, http.StatusUnauthorized, resp.StatusCode)
}

func TestOIDCCallersAreRateLimitedByIdentity(t *testing.T) {
	d := newTestDeps(t)
	raw := mintToken(t, d.pool, "static-agent", []string{"work"}, []string{"read"})
	srv := oidcServer(t, d, 1)

	first, _ := postMCP(t, srv.URL, "Bearer "+goodJWT)
	require.NotEqual(t, http.StatusTooManyRequests, first.StatusCode)
	second, _ := postMCP(t, srv.URL, "Bearer "+goodJWT)
	require.Equal(t, http.StatusTooManyRequests, second.StatusCode)
	otherSubject, _ := postMCP(t, srv.URL, "Bearer "+otherJWT)
	require.NotEqual(t, http.StatusTooManyRequests, otherSubject.StatusCode)
	otherSubject, _ = postMCP(t, srv.URL, "Bearer "+otherJWT)
	require.Equal(t, http.StatusTooManyRequests, otherSubject.StatusCode)
	other, _ := postMCP(t, srv.URL, "Bearer "+raw)
	require.NotEqual(t, http.StatusTooManyRequests, other.StatusCode)
}

func reqWithCaller(raw string, caller any) *sdk.CallToolRequest {
	req := reqWithToken(raw)
	req.Extra.TokenInfo = &sdkauth.TokenInfo{Extra: map[string]any{callerKey: caller}}
	return req
}

func TestAuthenticateReturnsTheVerifiedOIDCCaller(t *testing.T) {
	d := newTestDeps(t)
	caller := &store.AgentToken{ID: "oidc:sub-1", Name: "alice", Scopes: []string{"work"}}
	tok, err := authenticate(context.Background(), d.pool, reqWithCaller(goodJWT, caller))
	require.NoError(t, err)
	require.Equal(t, caller, tok)
}

func TestAuthenticateIgnoresACallerThatIsNotAnOIDCIdentity(t *testing.T) {
	d := newTestDeps(t)
	forged := &store.AgentToken{ID: "some-token-id", Name: "forged", Scopes: []string{"work"}}
	for _, caller := range []any{forged, (*store.AgentToken)(nil), "oidc:text", nil} {
		_, err := authenticate(context.Background(), d.pool, reqWithCaller("bogus", caller))
		require.ErrorIs(t, err, ErrUnauthenticated)
	}

	raw := mintToken(t, d.pool, "real-one", []string{"home"}, []string{"read"})
	tok, err := authenticate(context.Background(), d.pool, reqWithCaller(raw, forged))
	require.NoError(t, err)
	require.Equal(t, "real-one", tok.Name)
}

func TestOIDCRefusesAStaticTokenTheToolsCouldNotRead(t *testing.T) {
	d := newTestDeps(t)
	raw := mintToken(t, d.pool, "static-agent", []string{"work"}, []string{"read"})
	srv := oidcServer(t, d, 0)
	for _, scheme := range []string{"bearer ", "BEARER ", "Bearer  "} {
		resp, body := postMCP(t, srv.URL, scheme+raw)
		require.Equal(t, http.StatusUnauthorized, resp.StatusCode, scheme)
		require.Equal(t, "invalid token\n", body)
	}
	resp, _ := postMCP(t, srv.URL, "bearer "+goodJWT)
	require.NotEqual(t, http.StatusUnauthorized, resp.StatusCode)
}

func TestOIDCWithoutAMetadataURLSendsNoChallenge(t *testing.T) {
	d := newTestDeps(t)
	srv := httptest.NewServer(NewHandler(d.pool, d.pages, d.order, d.types, 0, nil, WithOIDC(fakeChecker{}, "")))
	t.Cleanup(srv.Close)
	for _, authorization := range []string{"", "Bearer " + noScopeJWT} {
		resp, _ := postMCP(t, srv.URL, authorization)
		require.Empty(t, resp.Header.Values("WWW-Authenticate"))
	}
}
