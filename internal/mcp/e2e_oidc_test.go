package mcp

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"

	"github.com/dhia/balise/internal/oidc"
	"github.com/dhia/balise/internal/testutil"
)

// switchingRoundTripper sends the current bearer and keeps the last status it saw.
type switchingRoundTripper struct {
	bearer     atomic.Value
	lastStatus atomic.Int64
}

func (rt *switchingRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	req.Header.Set("Authorization", "Bearer "+rt.bearer.Load().(string))
	resp, err := http.DefaultTransport.RoundTrip(req)
	if err == nil {
		rt.lastStatus.Store(int64(resp.StatusCode))
	}
	return resp, err
}

func TestEndToEndWithATokenFromAnIssuer(t *testing.T) {
	const audience = "api://kb"
	ctx := context.Background()
	d := newTestDeps(t)
	seedPage(t, d.pool, "work", "granted", "the turbine spins clockwise")
	seedPage(t, d.pool, "client-acme", "ungranted", "the turbine spins backwards")

	issuer := testutil.NewIssuer(t)
	verifier, err := oidc.NewVerifier(ctx, oidc.Config{Issuer: issuer.URL, Audience: audience})
	require.NoError(t, err)
	srv := httptest.NewServer(NewHandler(d.pool, d.pages, d.order, d.types, 0, nil, WithOIDC(verifier, testMetadataURL)))
	t.Cleanup(srv.Close)

	person := map[string]any{"preferred_username": "alice@example.com", "roles": []string{"Balise.Scope.work"}}
	rt := &switchingRoundTripper{}
	rt.bearer.Store(issuer.Sign(t, issuer.Claims(audience, person)))
	client := sdk.NewClient(&sdk.Implementation{Name: "test-client", Version: "0.0.1"}, nil)
	session, err := client.Connect(ctx, &sdk.StreamableClientTransport{Endpoint: srv.URL, HTTPClient: &http.Client{Transport: rt}}, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = session.Close() })

	tools, err := session.ListTools(ctx, nil)
	require.NoError(t, err)
	require.NotEmpty(t, tools.Tools)

	search := &sdk.CallToolParams{Name: "search", Arguments: map[string]any{"query": "turbine"}}
	found, err := session.CallTool(ctx, search)
	require.NoError(t, err)
	require.False(t, found.IsError)
	require.Contains(t, resultText(t, found), "clockwise")
	require.NotContains(t, resultText(t, found), "backwards")

	remembered, err := session.CallTool(ctx, &sdk.CallToolParams{
		Name: "remember", Arguments: map[string]any{"text": "seen from a signed-in caller", "scope": "work"},
	})
	require.NoError(t, err)
	require.False(t, remembered.IsError)
	require.Contains(t, resultText(t, remembered), "work/memory/alice@example.com-")

	otherAudience, _ := postMCP(t, srv.URL, "Bearer "+issuer.Sign(t, issuer.Claims("api://other", person)))
	require.Equal(t, http.StatusUnauthorized, otherAudience.StatusCode)

	expired := issuer.Claims(audience, person)
	expired["exp"] = time.Now().Add(-time.Minute).Unix()
	rt.bearer.Store(issuer.Sign(t, expired))
	_, err = session.CallTool(ctx, search)
	require.Error(t, err)
	require.Equal(t, int64(http.StatusUnauthorized), rt.lastStatus.Load())
}
