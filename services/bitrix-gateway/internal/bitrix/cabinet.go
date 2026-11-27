package bitrix

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"time"
)

const cabinetPath = "/settings/license.php"
const cabinetQuery = "IFRAME=Y&IFRAME_TYPE=SIDE_SLIDER"
const maxCabinetHTML = 1 << 20

var (
	ErrCabinetOrigin         = errors.New("cabinet_wrong_origin")
	ErrCabinetSession        = errors.New("cabinet_invalid_session")
	ErrCabinetSessionExpired = errors.New("session_expired")
	ErrCabinetForbidden      = errors.New("cabinet_forbidden")
	ErrCabinetRedirect       = errors.New("cabinet_redirect_blocked")
	ErrCabinetTransport      = errors.New("cabinet_transport_error")
	ErrCabinetResponse       = errors.New("cabinet_invalid_response")
)

// CabinetSession binds the supplied session credential to one exact HTTPS
// origin. The adapter does not acquire, persist, or refresh credentials.
type CabinetSession struct {
	Origin  string
	Cookies []http.Cookie
}

// CabinetReader shares the portal's REST limiter. It has no browser or general
// purpose HTTP entry point.
type CabinetReader struct {
	client    *Client
	origin    string
	transport *http.Transport
}

// NewCabinetReader uses the webhook's origin. Nil roots use the system trust
// store. Explicit roots allow an isolated test CA without skipping TLS checks.
func (c *Client) NewCabinetReader(roots *x509.CertPool) (*CabinetReader, error) {
	if c.webhook.Scheme != "https" || c.webhook.User != nil || c.webhook.Hostname() == "" {
		return nil, ErrCabinetOrigin
	}
	if roots != nil {
		roots = roots.Clone()
	}
	return &CabinetReader{
		client: c,
		origin: (&url.URL{Scheme: "https", Host: c.webhook.Host}).String(),
		transport: &http.Transport{
			DisableKeepAlives:   true,
			DialContext:         (&net.Dialer{Timeout: 10 * time.Second}).DialContext,
			TLSHandshakeTimeout: 10 * time.Second,
			TLSClientConfig:     &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots},
		},
	}, nil
}

// Read fetches only the confirmed tariff document. A single RoundTrip avoids
// following redirects or loading anything linked from the response.
func (r *CabinetReader) Read(ctx context.Context, session CabinetSession) (CabinetTerms, error) {
	var empty CabinetTerms
	if session.Origin != r.origin {
		return empty, ErrCabinetOrigin
	}
	if len(session.Cookies) == 0 {
		return empty, ErrCabinetSession
	}
	seen := make(map[string]bool, len(session.Cookies))
	ctx, cancel := context.WithTimeout(ctx, r.client.opts.RequestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, r.origin+cabinetPath+"?"+cabinetQuery, nil)
	if err != nil {
		return empty, ErrCabinetOrigin
	}
	req.Header.Set("Accept", "text/html")
	for _, supplied := range session.Cookies {
		cookie := http.Cookie{Name: supplied.Name, Value: supplied.Value}
		if cookie.Valid() != nil || cookie.Value == "" || seen[cookie.Name] {
			return empty, ErrCabinetSession
		}
		seen[cookie.Name] = true
		req.AddCookie(&cookie)
	}
	if err := ctx.Err(); err != nil {
		return empty, err
	}
	if err := r.client.wait(ctx, "cabinet.license"); err != nil {
		return empty, err
	}
	if err := ctx.Err(); err != nil {
		return empty, err
	}
	resp, err := r.transport.RoundTrip(tracePortalSend(req, "cabinet", r.client.opts.PortalSent))
	if err != nil {
		if ctx.Err() != nil {
			return empty, ctx.Err()
		}
		return empty, ErrCabinetTransport
	}
	defer resp.Body.Close()

	switch {
	case resp.StatusCode == http.StatusUnauthorized:
		return empty, ErrCabinetSessionExpired
	case resp.StatusCode == http.StatusForbidden:
		return empty, ErrCabinetForbidden
	case resp.StatusCode >= 300 && resp.StatusCode < 400:
		return empty, ErrCabinetRedirect
	case resp.StatusCode != http.StatusOK:
		return empty, ErrCabinetResponse
	}
	contentType, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if err != nil || contentType != "text/html" {
		return empty, ErrCabinetResponse
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxCabinetHTML+1))
	if err != nil || len(body) > maxCabinetHTML {
		return empty, ErrCabinetResponse
	}
	terms, err := parseCabinetHTML(bytes.NewReader(body))
	if err == nil {
		terms.SessionRenewalHint = cabinetRenewalHint(resp.Cookies(), seen, time.Now())
	}
	return terms, err
}

func cabinetRenewalHint(cookies []*http.Cookie, sent map[string]bool, now time.Time) string {
	var hint string
	for _, cookie := range cookies {
		if !sent[cookie.Name] || cookie.Value == "" || cookie.MaxAge < 0 {
			continue
		}
		if cookie.MaxAge > 0 || cookie.Expires.After(now) {
			return "cookie_expiry_advertised"
		}
		if cookie.Expires.IsZero() {
			hint = "session_cookie_reissued"
		}
	}
	return hint
}
