package oidc

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/dhia/balise/internal/ratelimit"
)

const (
	frontURL    = "https://kb.example"
	frontClient = "public-client"
	loopbackURI = "http://localhost:33418/callback"
)

type fakeTokenEndpoint struct {
	calls  int
	form   url.Values
	header http.Header
	answer http.HandlerFunc
}

func newTestFront(t *testing.T, answer http.HandlerFunc) (http.Handler, *fakeTokenEndpoint) {
	t.Helper()
	fake := &fakeTokenEndpoint{answer: answer}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fake.calls++
		_ = r.ParseForm()
		fake.form, fake.header = r.PostForm, r.Header
		fake.answer(w, r)
	}))
	t.Cleanup(srv.Close)
	front, err := NewFront(FrontConfig{PublicURL: frontURL, ClientID: frontClient, Scope: "api://kb/access"},
		"https://issuer.example/authorize?tenant=one", srv.URL+"/token", srv.Client())
	require.NoError(t, err)
	mux := http.NewServeMux()
	front.Register(mux)
	return mux, fake
}

func answerJSON(status int, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}
}

func do(h http.Handler, method, target, contentType, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func postForm(h http.Handler, form url.Values) *httptest.ResponseRecorder {
	return do(h, http.MethodPost, "/oauth/token", "application/x-www-form-urlencoded", form.Encode())
}

func TestFrontMetadataIsExact(t *testing.T) {
	h, _ := newTestFront(t, nil)
	rec := do(h, http.MethodGet, "/.well-known/oauth-authorization-server", "", "")
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, "application/json", rec.Header().Get("Content-Type"))
	require.JSONEq(t, `{
		"issuer": "https://kb.example",
		"authorization_endpoint": "https://kb.example/oauth/authorize",
		"token_endpoint": "https://kb.example/oauth/token",
		"registration_endpoint": "https://kb.example/oauth/register",
		"response_types_supported": ["code"],
		"grant_types_supported": ["authorization_code", "refresh_token"],
		"code_challenge_methods_supported": ["S256"],
		"token_endpoint_auth_methods_supported": ["none"]
	}`, rec.Body.String())
}

func TestResourceMetadataIsExact(t *testing.T) {
	rec := do(ResourceMetadataHandler(frontURL+"/mcp", []string{frontURL}), http.MethodGet, "/", "", "")
	require.Equal(t, http.StatusOK, rec.Code)
	require.JSONEq(t, `{"resource":"https://kb.example/mcp","authorization_servers":["https://kb.example"],"bearer_methods_supported":["header"]}`,
		rec.Body.String())
}

func TestRegisterEchoesLoopbackRedirects(t *testing.T) {
	h, fake := newTestFront(t, nil)
	rec := do(h, http.MethodPost, "/oauth/register", "application/json",
		`{"client_name":"x","client_id":"mine","redirect_uris":["http://localhost:1/callback","http://127.0.0.1:2/cb"]}`)
	require.Equal(t, http.StatusCreated, rec.Code)
	var got map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
	require.Equal(t, frontClient, got["client_id"])
	require.Equal(t, "none", got["token_endpoint_auth_method"])
	require.Equal(t, []any{"http://localhost:1/callback", "http://127.0.0.1:2/cb"}, got["redirect_uris"])
	require.Zero(t, fake.calls)
}

func TestRegisterRefusesBadRequests(t *testing.T) {
	h, _ := newTestFront(t, nil)
	for name, body := range map[string]string{
		"remote":       `{"redirect_uris":["https://evil.example/cb"]}`,
		"one is bad":   `{"redirect_uris":["http://localhost:1/cb","https://evil.example/cb"]}`,
		"no port":      `{"redirect_uris":["http://127.0.0.1/cb"]}`,
		"none":         `{}`,
		"not json":     `nope`,
		"not a string": `{"redirect_uris":[1]}`,
	} {
		require.Equal(t, http.StatusBadRequest, do(h, http.MethodPost, "/oauth/register", "application/json", body).Code, name)
	}
	huge := `{"client_name":"` + strings.Repeat("a", 70<<10) + `","redirect_uris":["http://localhost:1/cb"]}`
	require.Equal(t, http.StatusRequestEntityTooLarge, do(h, http.MethodPost, "/oauth/register", "application/json", huge).Code)
}

func authorizeQuery(overrides map[string]string) string {
	q := url.Values{
		"response_type": {"code"}, "client_id": {"client-chosen"}, "scope": {"everything"}, "state": {"s t&x=1"},
		"redirect_uri": {loopbackURI}, "code_challenge": {"challenge"}, "code_challenge_method": {"S256"},
		"resource": {frontURL + "/mcp"}, "prompt": {"none"},
	}
	for name, value := range overrides {
		if value == "" {
			q.Del(name)
			continue
		}
		q.Set(name, value)
	}
	return "/oauth/authorize?" + q.Encode()
}

func TestAuthorizeRedirectsToTheIssuer(t *testing.T) {
	h, _ := newTestFront(t, nil)
	rec := do(h, http.MethodGet, authorizeQuery(nil), "", "")
	require.Equal(t, http.StatusFound, rec.Code)
	target, err := url.Parse(rec.Header().Get("Location"))
	require.NoError(t, err)
	require.Equal(t, "issuer.example", target.Host)
	require.Equal(t, "/authorize", target.Path)
	require.Equal(t, url.Values{
		"tenant": {"one"}, "response_type": {"code"}, "client_id": {frontClient},
		"scope": {"api://kb/access offline_access"}, "state": {"s t&x=1"}, "redirect_uri": {loopbackURI},
		"code_challenge": {"challenge"}, "code_challenge_method": {"S256"},
	}, target.Query())
}

func TestAuthorizeRefusesWhatItMust(t *testing.T) {
	h, _ := newTestFront(t, nil)
	cases := map[string]map[string]string{
		"no challenge":      {"code_challenge": ""},
		"no method":         {"code_challenge_method": ""},
		"plain method":      {"code_challenge_method": "plain"},
		"token response":    {"response_type": "token"},
		"no redirect":       {"redirect_uri": ""},
		"remote redirect":   {"redirect_uri": "https://evil.example/cb"},
		"https loopback":    {"redirect_uri": "https://localhost:1/cb"},
		"userinfo trick":    {"redirect_uri": "http://localhost:1@evil.example/cb"},
		"userinfo loopback": {"redirect_uri": "http://evil.example@localhost:1/cb"},
		"suffix trick":      {"redirect_uri": "http://localhost.evil.example:1/cb"},
		"backslash trick":   {"redirect_uri": `http://localhost\@evil.example/cb`},
		"other loopback":    {"redirect_uri": "http://127.0.0.2:1/cb"},
		"custom scheme":     {"redirect_uri": "javascript://localhost:1/%0aalert(1)"},
		"fragment":          {"redirect_uri": "http://localhost:1/cb#x"},
		"no port":           {"redirect_uri": "http://localhost/cb"},
		"empty port":        {"redirect_uri": "http://127.0.0.1:/cb"},
	}
	for name, overrides := range cases {
		t.Run(name, func(t *testing.T) {
			rec := do(h, http.MethodGet, authorizeQuery(overrides), "", "")
			require.Equal(t, http.StatusBadRequest, rec.Code)
			require.Empty(t, rec.Header().Get("Location"))
			require.NotContains(t, rec.Body.String(), "evil")
		})
	}
	repeated := do(h, http.MethodGet, authorizeQuery(nil)+"&redirect_uri=https%3A%2F%2Fevil.example", "", "")
	require.Equal(t, http.StatusBadRequest, repeated.Code)
}

func TestTokenForwardsTheCodeExchange(t *testing.T) {
	h, fake := newTestFront(t, answerJSON(http.StatusOK, `{"access_token":"x"}`))
	req := httptest.NewRequest(http.MethodPost, "/oauth/token?code=from-query", strings.NewReader(url.Values{
		"grant_type": {"authorization_code"}, "code": {"c"}, "code_verifier": {"v"}, "redirect_uri": {loopbackURI},
		"client_id": {"client-chosen"}, "scope": {"everything"}, "resource": {frontURL + "/mcp"},
		"Client_ID": {"x"}, "SCOPE": {"x"}, "client_secret": {"x"}, "client_assertion": {"x"}, "Code": {"x"},
	}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Authorization", "Basic abc")
	req.Header.Set("Cookie", "session=1")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, `{"access_token":"x"}`, rec.Body.String())
	require.Equal(t, "application/json", rec.Header().Get("Content-Type"))
	require.Equal(t, "nosniff", rec.Header().Get("X-Content-Type-Options"))
	require.Equal(t, "no-store", rec.Header().Get("Cache-Control"))
	require.Equal(t, url.Values{
		"grant_type": {"authorization_code"}, "code": {"c"}, "code_verifier": {"v"},
		"redirect_uri": {loopbackURI}, "client_id": {frontClient},
	}, fake.form)
	require.Empty(t, fake.header.Get("Authorization"))
	require.Empty(t, fake.header.Get("Cookie"))
}

func TestTokenForwardsARefreshAndForcesTheClient(t *testing.T) {
	h, fake := newTestFront(t, answerJSON(http.StatusOK, `{}`))
	rec := postForm(h, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {"r"}})
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {"r"}, "client_id": {frontClient}}, fake.form)
}

func TestTokenReturnsTheIssuersRefusalUnchanged(t *testing.T) {
	h, _ := newTestFront(t, answerJSON(http.StatusBadRequest, `{"error":"invalid_grant"}`))
	rec := postForm(h, url.Values{"grant_type": {"authorization_code"}, "code": {"c"}})
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Equal(t, `{"error":"invalid_grant"}`, rec.Body.String())
	require.Equal(t, "application/json", rec.Header().Get("Content-Type"))
	require.Equal(t, "nosniff", rec.Header().Get("X-Content-Type-Options"))
	require.Equal(t, "no-store", rec.Header().Get("Cache-Control"))
}

func TestTokenRefusesWithoutCallingTheIssuer(t *testing.T) {
	h, fake := newTestFront(t, answerJSON(http.StatusOK, `{}`))
	require.Equal(t, http.StatusBadRequest, postForm(h, url.Values{"grant_type": {"password"}, "username": {"u"}}).Code)
	require.Equal(t, http.StatusBadRequest, postForm(h, url.Values{}).Code)
	require.Equal(t, http.StatusBadRequest, postForm(h, url.Values{"grant_type": {"refresh_token", "password"}}).Code)
	require.Equal(t, http.StatusRequestEntityTooLarge,
		postForm(h, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {strings.Repeat("a", 65<<10)}}).Code)
	require.Zero(t, fake.calls)
}

func TestTokenNeverFollowsARedirectFromTheIssuer(t *testing.T) {
	followed := false
	elsewhere := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { followed = true }))
	t.Cleanup(elsewhere.Close)
	h, _ := newTestFront(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, elsewhere.URL, http.StatusTemporaryRedirect)
	})
	postForm(h, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {"r"}})
	require.False(t, followed, "the form holds a credential and must not travel to another host")
}

func TestTokenAnswers502WhenTheIssuerFails(t *testing.T) {
	front, err := NewFront(FrontConfig{PublicURL: frontURL, ClientID: frontClient, Scope: "s"}, "https://i.example/a", "http://127.0.0.1:1/t", nil)
	require.NoError(t, err)
	mux := http.NewServeMux()
	front.Register(mux)
	rec := postForm(mux, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {"r"}})
	require.Equal(t, http.StatusBadGateway, rec.Code)
	require.NotContains(t, rec.Body.String(), "127.0.0.1")

	h, _ := newTestFront(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "{"+strings.Repeat("a", 2<<20))
	})
	require.Equal(t, http.StatusBadGateway, postForm(h, url.Values{"grant_type": {"refresh_token"}}).Code)
}

func TestNewFrontRefusesAnIncompleteConfig(t *testing.T) {
	full := FrontConfig{PublicURL: frontURL, ClientID: frontClient, Scope: "s"}
	const authz, token = "https://i.example/a", "https://i.example/t"
	for name, tc := range map[string]struct {
		cfg          FrontConfig
		authz, token string
	}{
		"public URL": {FrontConfig{ClientID: "c", Scope: "s"}, authz, token},
		"client id":  {FrontConfig{PublicURL: frontURL, Scope: "s"}, authz, token},
		"scope":      {FrontConfig{PublicURL: frontURL, ClientID: "c"}, authz, token},
		"authorize":  {full, "", token},
		"token":      {full, authz, ""},
	} {
		_, err := NewFront(tc.cfg, tc.authz, tc.token, nil)
		require.Error(t, err, name)
	}
}

func TestFrontDoesNotRepeatOfflineAccess(t *testing.T) {
	front, err := NewFront(FrontConfig{PublicURL: frontURL, ClientID: "c", Scope: "offline_access api"}, "https://i.example/a", "https://i.example/t", nil)
	require.NoError(t, err)
	mux := http.NewServeMux()
	front.Register(mux)
	target, err := url.Parse(do(mux, http.MethodGet, authorizeQuery(nil), "", "").Header().Get("Location"))
	require.NoError(t, err)
	require.Equal(t, "offline_access api", target.Query().Get("scope"))
}

func TestFrontDropsARepeatedResource(t *testing.T) {
	h, fake := newTestFront(t, answerJSON(http.StatusOK, `{}`))
	require.Equal(t, http.StatusFound, do(h, http.MethodGet, authorizeQuery(nil)+"&resource=https%3A%2F%2Fother", "", "").Code)
	form := url.Values{"grant_type": {"refresh_token"}, "refresh_token": {"r"}, "resource": {"a", "b"}, "extra": {"a", "b"}}
	require.Equal(t, http.StatusOK, postForm(h, form).Code)
	require.NotContains(t, fake.form, "resource")
	require.NotContains(t, fake.form, "extra")
}

func TestTokenRefusesARemoteRedirectURI(t *testing.T) {
	h, fake := newTestFront(t, answerJSON(http.StatusOK, `{}`))
	for _, uri := range []string{"https://evil.example/cb", "http://localhost/cb", ""} {
		form := url.Values{"grant_type": {"authorization_code"}, "code": {"c"}, "redirect_uri": {uri}}
		require.Equal(t, http.StatusBadRequest, postForm(h, form).Code, uri)
	}
	require.Zero(t, fake.calls)
}

func TestTokenDoesNotRelayAnAnswerThatIsNotJSON(t *testing.T) {
	for _, body := range []string{"<html>secret page</html>", "", "[1]", `"secret"`} {
		h, _ := newTestFront(t, answerJSON(http.StatusOK, body))
		rec := postForm(h, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {"r"}})
		require.Equal(t, http.StatusBadGateway, rec.Code)
		require.Equal(t, "application/json", rec.Header().Get("Content-Type"))
		require.JSONEq(t, `{"error":"temporarily_unavailable","error_description":"the issuer did not give a usable answer"}`, rec.Body.String())
	}
	h, _ := newTestFront(t, answerJSON(http.StatusUnauthorized, " \n{\"error\":\"x\"}"))
	rec := postForm(h, url.Values{"grant_type": {"refresh_token"}})
	require.Equal(t, http.StatusUnauthorized, rec.Code)
	require.Equal(t, " \n{\"error\":\"x\"}", rec.Body.String())
}

func limitedFront(t *testing.T, tokenURL string, perMinute, concurrent int) http.Handler {
	t.Helper()
	front, err := NewFront(FrontConfig{PublicURL: frontURL, ClientID: frontClient, Scope: "s"}, "https://i.example/a", tokenURL, nil)
	require.NoError(t, err)
	front.tokenLimiter = ratelimit.NewRateLimiter(perMinute)
	front.registerLimiter = ratelimit.NewRateLimiter(perMinute)
	front.upstream = make(chan struct{}, concurrent)
	mux := http.NewServeMux()
	front.Register(mux)
	return mux
}

func requireLimited(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()
	require.Equal(t, http.StatusTooManyRequests, rec.Code)
	require.Equal(t, "60", rec.Header().Get("Retry-After"))
	require.Equal(t, "application/json", rec.Header().Get("Content-Type"))
}

func TestFrontLimitsEachAddress(t *testing.T) {
	var calls atomic.Int64
	issuer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		_, _ = io.WriteString(w, "{}")
	}))
	t.Cleanup(issuer.Close)
	h := limitedFront(t, issuer.URL, 1, 1)
	from := func(address, path, contentType, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		req.Header.Set("Content-Type", contentType)
		req.RemoteAddr = address
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	for path, request := range map[string]struct {
		contentType, body string
		status            int
	}{
		"/oauth/token":    {"application/x-www-form-urlencoded", "grant_type=refresh_token&refresh_token=r", http.StatusOK},
		"/oauth/register": {"application/json", `{"redirect_uris":["http://localhost:1/cb"]}`, http.StatusCreated},
	} {
		require.Equal(t, request.status, from("192.0.2.1:1000", path, request.contentType, request.body).Code)
		requireLimited(t, from("192.0.2.1:2000", path, request.contentType, request.body))
		require.Equal(t, request.status, from("192.0.2.2:1000", path, request.contentType, request.body).Code)
	}
	require.Equal(t, int64(2), calls.Load())
}

func TestTokenCapsConcurrentIssuerCalls(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	issuer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		entered <- struct{}{}
		<-release
		_, _ = io.WriteString(w, "{}")
	}))
	t.Cleanup(issuer.Close)
	h := limitedFront(t, issuer.URL, 100, 1)
	form := url.Values{"grant_type": {"refresh_token"}, "refresh_token": {"r"}}

	first := make(chan int, 1)
	go func() { first <- postForm(h, form).Code }()
	<-entered
	requireLimited(t, postForm(h, form))
	close(release)
	require.Equal(t, http.StatusOK, <-first)

	go func() { <-entered }()
	require.Equal(t, http.StatusOK, postForm(h, form).Code, "a finished call frees its slot")
}

func TestNewFrontUsesTheDocumentedLimits(t *testing.T) {
	front, err := NewFront(FrontConfig{PublicURL: frontURL, ClientID: "c", Scope: "s"}, "https://i.example/a", "https://i.example/t", nil)
	require.NoError(t, err)
	require.Equal(t, 16, cap(front.upstream))
	for _, limiter := range []*ratelimit.RateLimiter{front.tokenLimiter, front.registerLimiter} {
		for range 30 {
			require.True(t, limiter.Allow("a"))
		}
		require.False(t, limiter.Allow("a"))
	}
}

type slowReader struct {
	*httptest.ResponseRecorder
	onWrite func()
}

func (s slowReader) Write(p []byte) (int, error) {
	s.onWrite()
	return s.ResponseRecorder.Write(p)
}

func TestTokenFreesItsSlotBeforeAnsweringTheClient(t *testing.T) {
	issuer := httptest.NewServer(answerJSON(http.StatusOK, "{}"))
	t.Cleanup(issuer.Close)
	h := limitedFront(t, issuer.URL, 100, 1)
	form := url.Values{"grant_type": {"refresh_token"}, "refresh_token": {"r"}}
	during := 0
	slow := slowReader{httptest.NewRecorder(), func() { during = postForm(h, form).Code }}
	req := httptest.NewRequest(http.MethodPost, "/oauth/token", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	h.ServeHTTP(slow, req)
	require.Equal(t, http.StatusOK, during)
}

func TestFrontUsesTheConfiguredRateLimit(t *testing.T) {
	issuer := httptest.NewServer(answerJSON(http.StatusOK, "{}"))
	t.Cleanup(issuer.Close)
	cfg := FrontConfig{PublicURL: frontURL, ClientID: frontClient, Scope: "s", RatePerMinute: 2}
	front, err := NewFront(cfg, "https://i.example/a", issuer.URL, nil)
	require.NoError(t, err)
	mux := http.NewServeMux()
	front.Register(mux)
	token := func() *httptest.ResponseRecorder {
		return postForm(mux, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {"r"}})
	}
	register := func() *httptest.ResponseRecorder {
		return do(mux, http.MethodPost, "/oauth/register", "application/json", `{"redirect_uris":["http://localhost:1/cb"]}`)
	}
	for range 2 {
		require.Equal(t, http.StatusOK, token().Code)
		require.Equal(t, http.StatusCreated, register().Code)
	}
	requireLimited(t, token())
	requireLimited(t, register())

	cfg.RatePerMinute = -1
	_, err = NewFront(cfg, "https://i.example/a", issuer.URL, nil)
	require.ErrorContains(t, err, "rate")
}
