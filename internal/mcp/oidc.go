package mcp

import (
	"context"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	sdkauth "github.com/modelcontextprotocol/go-sdk/auth"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/dhia/balise/internal/oidc"
	"github.com/dhia/balise/internal/ratelimit"
	"github.com/dhia/balise/internal/store"
)

const (
	callerKey    = "balise.caller"
	oidcIDPrefix = "oidc:"

	// The SDK refuses a token without an expiry; this stands in for one, per request.
	staticTokenValidity = 24 * time.Hour
)

// TokenChecker verifies an access token and returns the caller it stands for.
type TokenChecker interface {
	Verify(ctx context.Context, raw string) (*oidc.Identity, error)
}

type handlerConfig struct {
	checker     TokenChecker
	metadataURL string
}

// HandlerOption adjusts NewHandler.
type HandlerOption func(*handlerConfig)

// WithOIDC also accepts tokens v verifies; a 401 then points clients at resourceMetadataURL, if set.
func WithOIDC(v TokenChecker, resourceMetadataURL string) HandlerOption {
	return func(c *handlerConfig) {
		c.checker = v
		c.metadataURL = resourceMetadataURL
	}
}

// bearerMiddleware accepts a static token or an access token, then applies the per-caller limit.
func bearerMiddleware(pool *pgxpool.Pool, cfg handlerConfig, limiter *ratelimit.RateLimiter, next http.Handler) http.Handler {
	verify := func(ctx context.Context, raw string, r *http.Request) (*sdkauth.TokenInfo, error) {
		// Tool handlers re-read a static token from the header, and only in the exact "Bearer " form.
		if !oidc.LooksLikeJWT(raw) && bearerToken(r.Header) != raw {
			slog.Warn("mcp: bearer refused", "error", "malformed authorization header")
			return nil, sdkauth.ErrInvalidToken
		}
		caller, err := resolveCaller(ctx, pool, cfg.checker, raw)
		if err != nil {
			slog.Warn("mcp: bearer refused", "error", err)
			// The SDK writes this error's text to the client, so it must stay fixed.
			return nil, sdkauth.ErrInvalidToken
		}
		expiration := time.Now().Add(staticTokenValidity)
		if caller.ExpiresAt != nil {
			expiration = *caller.ExpiresAt
		}
		return &sdkauth.TokenInfo{Expiration: expiration, Extra: map[string]any{callerKey: caller}}, nil
	}
	// The SDK writes this value into the challenge as is, and the challenge needs it quoted.
	quotedURL := ""
	if cfg.metadataURL != "" {
		quotedURL = `"` + cfg.metadataURL + `"`
	}
	admit := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		caller := callerFrom(sdkauth.TokenInfoFromContext(r.Context()))
		if caller == nil {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if isOIDCCaller(caller) && len(caller.Scopes) == 0 {
			if quotedURL != "" {
				w.Header().Set("WWW-Authenticate", "Bearer resource_metadata="+quotedURL)
			}
			http.Error(w, "no scope assigned", http.StatusForbidden)
			return
		}
		if !limiter.Allow(caller.ID) {
			http.Error(w, "rate limit exceeded", http.StatusTooManyRequests)
			return
		}
		next.ServeHTTP(w, r)
	})
	return sdkauth.RequireBearerToken(verify, &sdkauth.RequireBearerTokenOptions{ResourceMetadataURL: quotedURL})(admit)
}

func resolveCaller(ctx context.Context, pool *pgxpool.Pool, checker TokenChecker, raw string) (*store.AgentToken, error) {
	if !oidc.LooksLikeJWT(raw) {
		return lookupLiveToken(ctx, pool, raw)
	}
	identity, err := checker.Verify(ctx, raw)
	if err != nil {
		return nil, err
	}
	expiry := identity.Expiry
	return &store.AgentToken{
		ID:           oidcIDPrefix + identity.Subject,
		Name:         identity.Name,
		Scopes:       identity.Scopes,
		Capabilities: []string{"read", "remember", "propose"},
		ExpiresAt:    &expiry,
	}, nil
}

func callerFrom(info *sdkauth.TokenInfo) *store.AgentToken {
	if info == nil {
		return nil
	}
	caller, _ := info.Extra[callerKey].(*store.AgentToken)
	return caller
}

func isOIDCCaller(caller *store.AgentToken) bool {
	return strings.HasPrefix(caller.ID, oidcIDPrefix)
}

// verifiedCaller returns the OIDC caller bearerMiddleware attached to req, or nil.
func verifiedCaller(req *sdk.CallToolRequest) *store.AgentToken {
	if req == nil || req.Extra == nil {
		return nil
	}
	caller := callerFrom(req.Extra.TokenInfo)
	if caller == nil || !isOIDCCaller(caller) {
		return nil
	}
	return caller
}
