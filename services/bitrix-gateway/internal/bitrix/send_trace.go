package bitrix

import (
	"context"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"time"
)

// PortalSendObserver observes successful writes of an HTTP request to the
// connection. Retransmission inside net/http produces a separate event.
type PortalSendObserver func(ctx context.Context, source string, at time.Time)

type portalSendTransport struct {
	next    http.RoundTripper
	portal  *url.URL
	observe PortalSendObserver
}

func (t portalSendTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Scheme == t.portal.Scheme && req.URL.Host == t.portal.Host {
		req = tracePortalSend(req, "rest", t.observe)
	}
	return t.next.RoundTrip(req)
}

func tracePortalSend(req *http.Request, source string, observe PortalSendObserver) *http.Request {
	if observe == nil {
		return req
	}
	ctx := req.Context()
	trace := &httptrace.ClientTrace{WroteRequest: func(info httptrace.WroteRequestInfo) {
		if info.Err == nil {
			observe(ctx, source, time.Now())
		}
	}}
	return req.WithContext(httptrace.WithClientTrace(ctx, trace))
}
