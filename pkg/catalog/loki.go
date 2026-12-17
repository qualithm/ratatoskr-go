package catalog

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

// DefaultLokiLookback is how far back [LokiClient] asks Loki for label
// names and values. Without a start, Loki answers for its last 6 hours, so
// a service that logs nothing for longer (at warn level, a healthy one)
// drops out of the catalog and its rules read as unknown.
const DefaultLokiLookback = 7 * 24 * time.Hour

// LokiClient is a [LogQLClient] backed by the Loki HTTP API.
// Tenant headers (`X-Scope-OrgID`) are forwarded from the headers
// argument to [NewLokiClient].
type LokiClient struct {
	clientCommon

	// Lookback is the window label queries cover, ending now. Zero sends
	// no start or end, leaving Loki's own default. [NewLokiClient] sets
	// [DefaultLokiLookback].
	Lookback time.Duration

	// Now is overridden in tests; defaults to [time.Now].
	Now func() time.Time
}

// NewLokiClient returns a client targeting baseURL (e.g.
// "http://loki.observability.svc:3100"). Pass nil for hc to use
// [http.DefaultClient]; pass nil headers when no auth is required.
func NewLokiClient(baseURL string, hc *http.Client, headers http.Header) (*LokiClient, error) {
	common, err := newClientCommon(baseURL, hc, headers)
	if err != nil {
		return nil, err
	}
	return &LokiClient{clientCommon: common, Lookback: DefaultLokiLookback}, nil
}

// window returns the start and end parameters for a label query, or nil
// when Lookback is zero.
func (c *LokiClient) window() url.Values {
	if c.Lookback <= 0 {
		return nil
	}
	now := time.Now
	if c.Now != nil {
		now = c.Now
	}
	end := now()
	return url.Values{
		"start": {strconv.FormatInt(end.Add(-c.Lookback).UnixNano(), 10)},
		"end":   {strconv.FormatInt(end.UnixNano(), 10)},
	}
}

// LabelNames implements [LogQLClient].
func (c *LokiClient) LabelNames(ctx context.Context) ([]string, error) {
	var out []string
	if err := c.getJSON(ctx, "/loki/api/v1/labels", c.window(), &out); err != nil {
		return nil, err
	}
	return out, nil
}

// LabelValues implements [LogQLClient].
func (c *LokiClient) LabelValues(ctx context.Context, name string) ([]string, error) {
	var out []string
	if err := c.getJSON(ctx, "/loki/api/v1/label/"+name+"/values", c.window(), &out); err != nil {
		return nil, err
	}
	return out, nil
}
