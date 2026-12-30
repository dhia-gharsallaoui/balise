// Package oidc accepts access tokens from one OpenID Connect issuer and can front that
// issuer's sign-in endpoints for MCP clients.
package oidc

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	gooidc "github.com/coreos/go-oidc/v3/oidc"

	"github.com/dhia/balise/internal/vault"
)

const (
	DefaultScopesClaim = "roles"
	DefaultScopePrefix = "Balise.Scope."

	unknownName   = "unknown"
	maxNameBytes  = 200
	suffixHexLen  = 6
	issuerTimeout = 15 * time.Second
)

// ErrInvalid is wrapped by every token fault Verify reports.
var ErrInvalid = errors.New("invalid token")

// Config says which issuer and audience to accept, and which claims name the caller and its scopes.
type Config struct {
	Issuer      string
	Audience    string
	ScopesClaim string
	ScopePrefix string
	NameClaims  []string
}

// Identity is the caller a verified token stands for.
type Identity struct {
	Subject string
	Name    string
	Scopes  []string
	Expiry  time.Time
}

// Verifier checks tokens against one issuer's published keys.
type Verifier struct {
	cfg      Config
	provider *gooidc.Provider
	tokens   *gooidc.IDTokenVerifier
}

// DefaultNameClaims lists the claims tried, in order, to name a caller.
func DefaultNameClaims() []string {
	return []string{"preferred_username", "email", "azp", "sub"}
}

// NewVerifier fetches the issuer's discovery document; it fails if that cannot be read.
func NewVerifier(ctx context.Context, cfg Config) (*Verifier, error) {
	if cfg.Issuer == "" {
		return nil, errors.New("oidc: issuer is required")
	}
	if cfg.Audience == "" {
		return nil, errors.New("oidc: audience is required")
	}
	if err := RequireSecureURL(cfg.Issuer); err != nil {
		return nil, fmt.Errorf("oidc: issuer %w", err)
	}
	resolved := cfg.withDefaults()
	provider, err := gooidc.NewProvider(gooidc.ClientContext(ctx, newIssuerClient(nil)), cfg.Issuer)
	if err != nil {
		return nil, fmt.Errorf("oidc: read discovery of issuer %s: %w", cfg.Issuer, err)
	}
	if err := checkDiscovery(provider); err != nil {
		return nil, fmt.Errorf("oidc: discovery of issuer %s: %w", cfg.Issuer, err)
	}
	return &Verifier{
		cfg:      resolved,
		provider: provider,
		tokens:   provider.Verifier(&gooidc.Config{ClientID: cfg.Audience}),
	}, nil
}

func checkDiscovery(provider *gooidc.Provider) error {
	var document struct {
		Keys string `json:"jwks_uri"`
	}
	if err := provider.Claims(&document); err != nil {
		return fmt.Errorf("read document: %w", err)
	}
	if err := RequireSecureURL(document.Keys); err != nil {
		return fmt.Errorf("jwks_uri %w", err)
	}
	endpoint := provider.Endpoint()
	for _, optional := range []struct{ name, value string }{
		{"authorization_endpoint", endpoint.AuthURL}, {"token_endpoint", endpoint.TokenURL},
	} {
		// An issuer that only serves workloads may publish neither; the front refuses their absence.
		if optional.value == "" {
			continue
		}
		if err := RequireSecureURL(optional.value); err != nil {
			return fmt.Errorf("%s %w", optional.name, err)
		}
	}
	return nil
}

func (c Config) withDefaults() Config {
	if c.ScopesClaim == "" {
		c.ScopesClaim = DefaultScopesClaim
	}
	if c.ScopePrefix == "" {
		c.ScopePrefix = DefaultScopePrefix
	}
	if len(c.NameClaims) == 0 {
		c.NameClaims = DefaultNameClaims()
	}
	return c
}

// Verify checks raw's signature, issuer, audience and validity period, and returns its caller.
func (v *Verifier) Verify(ctx context.Context, raw string) (*Identity, error) {
	token, err := v.tokens.Verify(ctx, raw)
	if err != nil {
		return nil, fmt.Errorf("%w: %s", ErrInvalid, faultReason(err))
	}
	if token.Subject == "" {
		return nil, fmt.Errorf("%w: no subject", ErrInvalid)
	}
	var claims map[string]any
	if err := token.Claims(&claims); err != nil {
		return nil, fmt.Errorf("%w: malformed", ErrInvalid)
	}
	return &Identity{
		Subject: token.Subject,
		Name:    callerName(claims, v.cfg.NameClaims) + nameSuffix(v.cfg.Issuer, token.Subject),
		Scopes:  scopesFrom(claims[v.cfg.ScopesClaim], v.cfg.ScopePrefix),
		Expiry:  token.Expiry,
	}, nil
}

// Endpoints returns the issuer's authorization and token endpoints.
func (v *Verifier) Endpoints() (authorizationURL, tokenURL string) {
	endpoint := v.provider.Endpoint()
	return endpoint.AuthURL, endpoint.TokenURL
}

// faultReason names err's kind in fixed words: the library's own text quotes claim values.
func faultReason(err error) string {
	var expired *gooidc.TokenExpiredError
	if errors.As(err, &expired) {
		return "expired"
	}
	text := err.Error()
	for _, fault := range []struct{ prefix, reason string }{
		{"failed to verify signature: fetching keys", "issuer keys unavailable"},
		{"failed to verify signature", "signature not accepted"},
		{"oidc: id token issued by a different provider", "wrong issuer"},
		{"oidc: expected audience", "wrong audience"},
		{"oidc: current time", "not valid yet"},
	} {
		if strings.HasPrefix(text, fault.prefix) {
			return fault.reason
		}
	}
	return "malformed"
}

func callerName(claims map[string]any, names []string) string {
	for _, name := range names {
		if value, ok := claims[name].(string); ok && value != "" {
			return SanitizeName(value)
		}
	}
	return unknownName
}

// nameSuffix keeps apart callers whose name claims sanitise to the same text.
func nameSuffix(issuer, subject string) string {
	sum := sha256.Sum256([]byte(issuer + "|" + subject))
	return "-" + hex.EncodeToString(sum[:])[:suffixHexLen]
}

func scopesFrom(claim any, prefix string) []string {
	var scopes []string
	for _, entry := range claimEntries(claim) {
		scope, ok := strings.CutPrefix(entry, prefix)
		if !ok || strings.HasPrefix(scope, ".") || vault.ValidateSegment(scope) != nil {
			continue
		}
		scopes = append(scopes, scope)
	}
	return scopes
}

func claimEntries(claim any) []string {
	switch value := claim.(type) {
	case string:
		return strings.Fields(value)
	case []any:
		var entries []string
		for _, item := range value {
			if entry, ok := item.(string); ok {
				entries = append(entries, entry)
			}
		}
		return entries
	default:
		return nil
	}
}

// LooksLikeJWT reports whether raw has a JWT's three parts; static tokens never contain a dot.
func LooksLikeJWT(raw string) bool {
	return strings.Count(raw, ".") == 2
}

// SanitizeName maps s onto characters that are safe in a path segment, a commit author and created_by.
func SanitizeName(s string) string {
	name := strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '.', r == '_', r == '@', r == '-':
			return r
		default:
			return '-'
		}
	}, strings.ToLower(s))
	if name == "" || name == "." || name == ".." {
		return unknownName
	}
	undotted := strings.TrimLeft(name, ".")
	name = strings.Repeat("-", len(name)-len(undotted)) + undotted
	return name[:min(len(name), maxNameBytes)]
}
