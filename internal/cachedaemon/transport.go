package cachedaemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// Lease declares what the caller is displaying. Attach it to the context
// of a request with WithLease.
type Lease struct {
	Slot  string
	Group string
	Reset bool
}

type leaseKey struct{}

// WithLease returns a context whose requests through Transport lease the
// response in the daemon, which then keeps it fresh until the same slot
// is reset by another request.
func WithLease(ctx context.Context, l Lease) context.Context {
	return context.WithValue(ctx, leaseKey{}, l)
}

type maxAgeKey struct{}

// WithMaxAge sets how old a shared response may be for a request that holds
// no lease. It replaces the long default meant for one-off lookups, for
// requests that are repeated on a schedule but are not what the user is
// looking at, so the daemon should not keep them fresh itself.
func WithMaxAge(ctx context.Context, d time.Duration) context.Context {
	return context.WithValue(ctx, maxAgeKey{}, d)
}

func leaseFrom(ctx context.Context) (Lease, bool) {
	l, ok := ctx.Value(leaseKey{}).(Lease)
	return l, ok && l.Slot != ""
}

// unleasedMaxAge is how old a response may be for a request that holds no
// lease. Such requests (login lookup, version check, label lists) are
// one-offs, so a long age lets all instances share them.
const unleasedMaxAge = 5 * time.Minute

// Transport is an http.RoundTripper that sends cacheable GitHub calls
// through the daemon. Mutations, and everything while the daemon is
// unreachable, go straight to the base transport.
type Transport struct {
	base http.RoundTripper
	sh   *Shared
}

func (t *Transport) RoundTrip(req *http.Request) (*http.Response, error) {
	body, ok := cacheableBody(req)
	if !ok || !t.sh.usable() {
		return t.base.RoundTrip(req)
	}
	if body != nil {
		req.Body = io.NopCloser(bytes.NewReader(body))
	}

	maxAge := unleasedMaxAge
	if d, ok := req.Context().Value(maxAgeKey{}).(time.Duration); ok {
		maxAge = d
	}
	var spec *LeaseSpec
	if l, ok := leaseFrom(req.Context()); ok {
		maxAge = t.sh.interval
		spec = &LeaseSpec{
			Slot:       l.Slot,
			Group:      l.Group,
			Reset:      l.Reset,
			IntervalMS: t.sh.interval.Milliseconds(),
		}
	}

	hdr := req.Header.Clone()
	for _, h := range []string{"Accept-Encoding", "Content-Length", "Connection"} {
		hdr.Del(h)
	}
	res, err := t.sh.client.Fetch(req.Context(), FetchRequest{
		Method:   req.Method,
		URL:      req.URL.String(),
		Header:   hdr,
		Body:     body,
		MaxAgeMS: maxAge.Milliseconds(),
		Lease:    spec,
	})
	if err != nil {
		var se *StatusError
		switch {
		case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
			return nil, err
		case errors.As(err, &se):
			return nil, err
		}
		t.sh.markDegraded(err)
		if body != nil {
			req.Body = io.NopCloser(bytes.NewReader(body))
		}
		return t.base.RoundTrip(req)
	}
	return buildResponse(req, res), nil
}

// cacheableBody reports whether req may be served from the shared cache
// and returns its body. Reads are cacheable; so are GraphQL queries,
// which are POSTs. GraphQL mutations and every other write are not.
func cacheableBody(req *http.Request) ([]byte, bool) {
	switch req.Method {
	case http.MethodGet:
		return nil, true
	case http.MethodPost:
		if !strings.HasSuffix(req.URL.Path, "/graphql") || req.Body == nil {
			return nil, false
		}
		b, err := io.ReadAll(req.Body)
		_ = req.Body.Close()
		if err != nil {
			return nil, false
		}
		req.Body = io.NopCloser(bytes.NewReader(b))
		var p struct {
			Query string `json:"query"`
		}
		if json.Unmarshal(b, &p) != nil {
			return nil, false
		}
		q := strings.TrimSpace(p.Query)
		if strings.HasPrefix(q, "query") || strings.HasPrefix(q, "{") {
			return b, true
		}
		return nil, false
	}
	return nil, false
}

func buildResponse(req *http.Request, res FetchResponse) *http.Response {
	hdr := http.Header(res.Header).Clone()
	if hdr == nil {
		hdr = http.Header{}
	}
	hdr.Del("Content-Encoding")
	hdr.Set("Content-Length", fmt.Sprint(len(res.Body)))
	switch {
	case res.Stale:
		hdr.Set("X-Gh-Dash-Cache", "stale")
	case res.Cached:
		hdr.Set("X-Gh-Dash-Cache", "hit")
	default:
		hdr.Set("X-Gh-Dash-Cache", "miss")
	}
	return &http.Response{
		Status:        fmt.Sprintf("%d %s", res.Status, http.StatusText(res.Status)),
		StatusCode:    res.Status,
		Proto:         "HTTP/1.1",
		ProtoMajor:    1,
		ProtoMinor:    1,
		Header:        hdr,
		Body:          io.NopCloser(bytes.NewReader(res.Body)),
		ContentLength: int64(len(res.Body)),
		Request:       req,
	}
}
