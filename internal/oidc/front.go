package oidc

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
)

const (
	offlineAccess    = "offline_access"
	maxRequestBytes  = 64 << 10
	maxResponseBytes = 1 << 20

	authorizePath = "/oauth/authorize"
	tokenPath     = "/oauth/token"
	registerPath  = "/oauth/register"
)

// FrontConfig is what the sign-in front presents to clients and requests at the issuer.
type FrontConfig struct {
	PublicURL string
	ClientID  string
	Scope     string
}

// Front serves the sign-in endpoints MCP clients expect and passes them through to the issuer.
type Front struct {
	cfg          FrontConfig
	authorizeURL *url.URL
	tokenURL     string
	client       *http.Client
}

// NewFront builds a Front for the issuer's two endpoints; a nil client uses a default with a timeout.
func NewFront(cfg FrontConfig, authorizationURL, tokenURL string, client *http.Client) (*Front, error) {
	for _, required := range []struct{ name, value string }{
		{"public URL", cfg.PublicURL}, {"client id", cfg.ClientID}, {"scope", strings.TrimSpace(cfg.Scope)},
		{"issuer authorization endpoint", authorizationURL}, {"issuer token endpoint", tokenURL},
	} {
		if required.value == "" {
			return nil, fmt.Errorf("oidc front: %s is required", required.name)
		}
	}
	authorize, err := url.Parse(authorizationURL)
	if err != nil {
		return nil, fmt.Errorf("oidc front: issuer authorization endpoint: %w", err)
	}
	if !slices.Contains(strings.Fields(cfg.Scope), offlineAccess) {
		cfg.Scope += " " + offlineAccess
	}
	if client == nil {
		client = &http.Client{Timeout: issuerTimeout}
	}
	// A followed redirect would resend the code or refresh token to another host.
	direct := *client
	direct.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &Front{cfg: cfg, authorizeURL: authorize, tokenURL: tokenURL, client: &direct}, nil
}

// Register mounts the front's routes on mux.
func (f *Front) Register(mux *http.ServeMux) {
	mux.HandleFunc("GET /.well-known/oauth-authorization-server", f.metadata)
	mux.HandleFunc("POST "+registerPath, f.register)
	mux.HandleFunc("GET "+authorizePath, f.authorize)
	mux.HandleFunc("POST "+tokenPath, f.token)
}

// ResourceMetadataHandler describes resource and the authorization servers whose tokens it accepts.
func ResourceMetadataHandler(resource string, authorizationServers []string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{
			"resource":                 resource,
			"authorization_servers":    authorizationServers,
			"bearer_methods_supported": []string{"header"},
		})
	})
}

func (f *Front) metadata(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"issuer":                                f.cfg.PublicURL,
		"authorization_endpoint":                f.cfg.PublicURL + authorizePath,
		"token_endpoint":                        f.cfg.PublicURL + tokenPath,
		"registration_endpoint":                 f.cfg.PublicURL + registerPath,
		"response_types_supported":              []string{"code"},
		"grant_types_supported":                 []string{"authorization_code", "refresh_token"},
		"code_challenge_methods_supported":      []string{"S256"},
		"token_endpoint_auth_methods_supported": []string{"none"},
	})
}

func (f *Front) register(w http.ResponseWriter, r *http.Request) {
	var request struct {
		RedirectURIs []string `json:"redirect_uris"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxRequestBytes)).Decode(&request); err != nil {
		refuseBody(w, err, "invalid_client_metadata", "the body is not a valid registration request")
		return
	}
	if len(request.RedirectURIs) == 0 {
		writeError(w, http.StatusBadRequest, "invalid_redirect_uri", "redirect_uris is required")
		return
	}
	for _, uri := range request.RedirectURIs {
		if !isLoopbackRedirect(uri) {
			writeError(w, http.StatusBadRequest, "invalid_redirect_uri", "only http loopback redirects are accepted")
			return
		}
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"client_id":                  f.cfg.ClientID,
		"token_endpoint_auth_method": "none",
		"redirect_uris":              request.RedirectURIs,
		"grant_types":                []string{"authorization_code", "refresh_token"},
		"response_types":             []string{"code"},
	})
}

func (f *Front) authorize(w http.ResponseWriter, r *http.Request) {
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil || hasRepeated(query) {
		writeError(w, http.StatusBadRequest, "invalid_request", "the query is malformed or repeats a parameter")
		return
	}
	switch {
	case !isLoopbackRedirect(query.Get("redirect_uri")):
		writeError(w, http.StatusBadRequest, "invalid_request", "redirect_uri must be an http loopback address")
		return
	case query.Get("response_type") != "code":
		writeError(w, http.StatusBadRequest, "unsupported_response_type", "response_type must be code")
		return
	case query.Get("code_challenge") == "" || query.Get("code_challenge_method") != "S256":
		writeError(w, http.StatusBadRequest, "invalid_request", "an S256 code_challenge is required")
		return
	}

	target := *f.authorizeURL
	forwarded := target.Query()
	for _, name := range []string{"state", "redirect_uri", "code_challenge", "code_challenge_method"} {
		if query.Has(name) {
			forwarded.Set(name, query.Get(name))
		}
	}
	forwarded.Set("response_type", "code")
	forwarded.Set("client_id", f.cfg.ClientID)
	forwarded.Set("scope", f.cfg.Scope)
	target.RawQuery = forwarded.Encode()
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, target.String(), http.StatusFound)
}

func (f *Front) token(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	r.Body = http.MaxBytesReader(w, r.Body, maxRequestBytes)
	if err := r.ParseForm(); err != nil {
		refuseBody(w, err, "invalid_request", "the form is malformed")
		return
	}
	if hasRepeated(r.PostForm) {
		writeError(w, http.StatusBadRequest, "invalid_request", "the form repeats a parameter")
		return
	}
	if grant := r.PostForm.Get("grant_type"); grant != "authorization_code" && grant != "refresh_token" {
		writeError(w, http.StatusBadRequest, "unsupported_grant_type", "use authorization_code or refresh_token")
		return
	}

	form := url.Values{}
	for name, values := range r.PostForm {
		if name != "resource" && name != "scope" {
			form[name] = values
		}
	}
	form.Set("client_id", f.cfg.ClientID)

	status, contentType, body, err := f.exchange(r, form)
	if err != nil {
		slog.Warn("oidc front: token request failed", "error", err)
		writeError(w, http.StatusBadGateway, "temporarily_unavailable", "the issuer did not answer")
		return
	}
	if contentType != "" {
		w.Header().Set("Content-Type", contentType)
	}
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

func (f *Front) exchange(r *http.Request, form url.Values) (status int, contentType string, body []byte, err error) {
	req, err := http.NewRequestWithContext(r.Context(), http.MethodPost, f.tokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return 0, "", nil, fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	resp, err := f.client.Do(req)
	if err != nil {
		return 0, "", nil, fmt.Errorf("call issuer: %w", err)
	}
	defer resp.Body.Close()
	body, err = io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return 0, "", nil, fmt.Errorf("read issuer answer: %w", err)
	}
	if len(body) > maxResponseBytes {
		return 0, "", nil, errors.New("issuer answer is too large")
	}
	return resp.StatusCode, resp.Header.Get("Content-Type"), body, nil
}

func isLoopbackRedirect(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "http" || u.User != nil || strings.Contains(raw, "#") {
		return false
	}
	return u.Hostname() == "localhost" || u.Hostname() == "127.0.0.1"
}

func hasRepeated(values url.Values) bool {
	for name, entries := range values {
		// OAuth lets resource repeat, and it is never forwarded.
		if name != "resource" && len(entries) > 1 {
			return true
		}
	}
	return false
}

func refuseBody(w http.ResponseWriter, err error, code, description string) {
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		writeError(w, http.StatusRequestEntityTooLarge, "invalid_request", "the body is too large")
		return
	}
	writeError(w, http.StatusBadRequest, code, description)
}

func writeError(w http.ResponseWriter, status int, code, description string) {
	writeJSON(w, status, map[string]string{"error": code, "error_description": description})
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(body); err != nil {
		slog.Warn("oidc front: write answer", "error", err)
	}
}
