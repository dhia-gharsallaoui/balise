package oidc

import (
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
)

const (
	maxRedirects    = 10
	maxErrorRunes   = 200
	maxErrorReadLen = 8 << 10
)

// RequireSecureURL refuses a URL that is not https, unless it is http on a loopback host.
func RequireSecureURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" {
		return errors.New("must be an absolute URL")
	}
	if u.Scheme == "https" || (u.Scheme == "http" && isLoopbackHost(u.Hostname())) {
		return nil
	}
	return errors.New("must be https:// unless its host is loopback")
}

func isLoopbackHost(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// newIssuerClient fetches discovery and keys; a nil transport means the default one.
func newIssuerClient(transport http.RoundTripper) *http.Client {
	if transport == nil {
		transport = http.DefaultTransport
	}
	return &http.Client{
		Timeout:       issuerTimeout,
		Transport:     shortErrorTransport{next: transport},
		CheckRedirect: refuseInsecureRedirect,
	}
}

func refuseInsecureRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= maxRedirects {
		return errors.New("too many redirects")
	}
	if via[len(via)-1].URL.Scheme == "https" && req.URL.Scheme != "https" {
		return errors.New("refusing a redirect from https to a plain address")
	}
	if err := RequireSecureURL(req.URL.String()); err != nil {
		return fmt.Errorf("refusing a redirect: the target %w", err)
	}
	return nil
}

// shortErrorTransport trims failed answers, because go-oidc puts the whole body in its error.
type shortErrorTransport struct{ next http.RoundTripper }

func (t shortErrorTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.next.RoundTrip(req)
	if err != nil || resp.StatusCode < http.StatusBadRequest {
		return resp, err
	}
	defer resp.Body.Close()
	// A partly read body is still worth showing, and the status alone already fails the call.
	body, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorReadLen))
	text := []rune(strings.Join(strings.Fields(string(body)), " "))
	trimmed := *resp
	trimmed.Body = io.NopCloser(strings.NewReader(string(text[:min(len(text), maxErrorRunes)])))
	trimmed.ContentLength = -1
	return &trimmed, nil
}
