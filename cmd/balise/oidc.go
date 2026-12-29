package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/dhia/balise/internal/mcp"
	"github.com/dhia/balise/internal/oidc"
)

const maxOIDCRateLimit = 100000

// oidcSettings holds serve's OpenID Connect flags; an empty issuer means sign-in is off.
type oidcSettings struct {
	issuer, audience, scopesClaim, scopePrefix, nameClaims string

	front, clientID, scope, publicURL, rateLimit string
}

func addOIDCFlags(cmd *cobra.Command) *oidcSettings {
	s := &oidcSettings{}
	flags := cmd.Flags()
	text := func(target *string, name, env, fallback, usage string) {
		flags.StringVar(target, name, envOr(env, fallback), usage+" (env "+env+")")
	}
	text(&s.issuer, "oidc-issuer", "BALISE_OIDC_ISSUER", "", "OpenID Connect issuer whose access tokens /mcp accepts; empty turns this off")
	text(&s.audience, "oidc-audience", "BALISE_OIDC_AUDIENCE", "", "audience an access token must carry")
	text(&s.scopesClaim, "oidc-scopes-claim", "BALISE_OIDC_SCOPES_CLAIM", oidc.DefaultScopesClaim, "claim listing the caller's scopes")
	text(&s.scopePrefix, "oidc-scope-prefix", "BALISE_OIDC_SCOPE_PREFIX", oidc.DefaultScopePrefix, "prefix marking a scope in that claim")
	text(&s.nameClaims, "oidc-name-claims", "BALISE_OIDC_NAME_CLAIMS", strings.Join(oidc.DefaultNameClaims(), ","), "claims naming the caller, first present wins")
	text(&s.clientID, "oidc-client-id", "BALISE_OIDC_CLIENT_ID", "", "public client registered at the issuer, used by the front")
	text(&s.scope, "oidc-scope", "BALISE_OIDC_SCOPE", "", "scope the front requests at the issuer")
	text(&s.publicURL, "public-url", "BALISE_PUBLIC_URL", "", "this server's external base URL")

	text(&s.front, "oidc-front", "BALISE_OIDC_FRONT", "", "true serves the sign-in endpoints MCP clients expect and passes them through to the issuer")
	text(&s.rateLimit, "oidc-rate-limit", "BALISE_OIDC_RATE_LIMIT", strconv.Itoa(oidc.DefaultRatePerMinute),
		"requests per minute the front allows per client address, for each limited route")
	flags.Lookup("oidc-front").NoOptDefVal = "true"
	return s
}

func (s oidcSettings) frontOn() bool {
	return s.front == "true" || s.front == "1"
}

// ratePerMinute returns the configured limit; an empty setting means the default.
func (s oidcSettings) ratePerMinute() (int, error) {
	if s.rateLimit == "" {
		return oidc.DefaultRatePerMinute, nil
	}
	limit, err := strconv.Atoi(s.rateLimit)
	if err != nil || limit < 1 || limit > maxOIDCRateLimit {
		return 0, fmt.Errorf("BALISE_OIDC_RATE_LIMIT (--oidc-rate-limit) must be an integer from 1 to %d", maxOIDCRateLimit)
	}
	return limit, nil
}

// validate refuses a half-configured sign-in before anything listens.
func (s oidcSettings) validate() error {
	if !slices.Contains([]string{"", "true", "1", "false", "0"}, s.front) {
		return errors.New("BALISE_OIDC_FRONT (--oidc-front) must be true, 1, false or 0")
	}
	if s.issuer == "" {
		if s.frontOn() {
			return errors.New("the OIDC front needs an issuer: set BALISE_OIDC_ISSUER (or --oidc-issuer)")
		}
		return nil
	}
	if err := oidc.RequireSecureURL(s.issuer); err != nil {
		return fmt.Errorf("BALISE_OIDC_ISSUER (--oidc-issuer) %w", err)
	}
	if s.audience == "" {
		return errors.New("an OIDC issuer needs an audience: set BALISE_OIDC_AUDIENCE (or --oidc-audience)")
	}
	if s.frontOn() {
		for _, required := range []struct{ value, env, flag string }{
			{s.clientID, "BALISE_OIDC_CLIENT_ID", "--oidc-client-id"},
			{s.scope, "BALISE_OIDC_SCOPE", "--oidc-scope"},
			{s.publicURL, "BALISE_PUBLIC_URL", "--public-url"},
		} {
			if required.value == "" {
				return fmt.Errorf("the OIDC front is on but incomplete: set %s (or %s)", required.env, required.flag)
			}
		}
	}
	if s.frontOn() {
		if _, err := s.ratePerMinute(); err != nil {
			return err
		}
	}
	if s.frontOn() && s.audience == s.clientID {
		return errors.New("BALISE_OIDC_AUDIENCE (--oidc-audience) must differ from the front's client id, or ID tokens would pass as access tokens")
	}
	if s.publicURL == "" {
		return nil
	}
	return validatePublicURL(s.publicURL)
}

func validatePublicURL(raw string) error {
	if err := oidc.RequireSecureURL(raw); err != nil {
		return fmt.Errorf("BALISE_PUBLIC_URL (--public-url) %w", err)
	}
	u, err := url.Parse(raw)
	if err != nil {
		return errors.New("BALISE_PUBLIC_URL (--public-url) must be an absolute URL")
	}
	// Clients look for the metadata at the root of the host, so a base path could never be discovered.
	if strings.TrimSuffix(u.Path, "/") != "" || strings.ContainsAny(raw, "?#") || u.User != nil {
		return errors.New("BALISE_PUBLIC_URL (--public-url) must be a scheme and host only")
	}
	return nil
}

func (s oidcSettings) nameClaimList() []string {
	var names []string
	for _, name := range strings.Split(s.nameClaims, ",") {
		if name = strings.TrimSpace(name); name != "" {
			names = append(names, name)
		}
	}
	return names
}

// mount adds the metadata and sign-in routes to mux and returns the options /mcp needs; both are empty when off.
func (s oidcSettings) mount(ctx context.Context, mux *http.ServeMux) ([]mcp.HandlerOption, error) {
	if s.issuer == "" {
		return nil, nil
	}
	verifier, err := oidc.NewVerifier(ctx, oidc.Config{
		Issuer: s.issuer, Audience: s.audience,
		ScopesClaim: s.scopesClaim, ScopePrefix: s.scopePrefix, NameClaims: s.nameClaimList(),
	})
	if err != nil {
		return nil, err
	}
	// Otherwise the web UI would answer undefined discovery paths with its index page.
	mux.Handle("/.well-known/", http.NotFoundHandler())
	publicURL := strings.TrimSuffix(s.publicURL, "/")
	if publicURL == "" {
		return []mcp.HandlerOption{mcp.WithOIDC(verifier, "")}, nil
	}

	authorizationServer := s.issuer
	if s.frontOn() {
		limit, err := s.ratePerMinute()
		if err != nil {
			return nil, err
		}
		authorizationURL, tokenURL := verifier.Endpoints()
		front, err := oidc.NewFront(
			oidc.FrontConfig{PublicURL: publicURL, ClientID: s.clientID, Scope: s.scope, RatePerMinute: limit}, authorizationURL, tokenURL, nil)
		if err != nil {
			return nil, err
		}
		front.Register(mux)
		authorizationServer = publicURL
	}

	const metadataPath = "/.well-known/oauth-protected-resource"
	metadata := oidc.ResourceMetadataHandler(publicURL+"/mcp", []string{authorizationServer})
	mux.Handle("GET "+metadataPath, metadata)
	mux.Handle("GET "+metadataPath+"/mcp", metadata)
	return []mcp.HandlerOption{mcp.WithOIDC(verifier, publicURL+metadataPath+"/mcp")}, nil
}
