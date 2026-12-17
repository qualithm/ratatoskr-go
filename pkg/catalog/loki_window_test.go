package catalog_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/qualithm/ratatoskr-go/pkg/catalog"
)

// queryRecorder serves empty Loki label responses and keeps each request's
// query parameters by path.
type queryRecorder struct {
	mu    sync.Mutex
	query map[string]url.Values
}

func (q *queryRecorder) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q.mu.Lock()
		q.query[r.URL.Path] = r.URL.Query()
		q.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"status": "success", "data": []string{}})
	})
}

func TestLokiClientLabelWindow(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 17, 2, 0, 0, 0, time.UTC)
	for name, tc := range map[string]struct {
		lookback  *time.Duration
		wantStart time.Time
		wantNone  bool
	}{
		"default covers seven days":  {wantStart: now.Add(-catalog.DefaultLokiLookback)},
		"override":                   {lookback: ptr(24 * time.Hour), wantStart: now.Add(-24 * time.Hour)},
		"zero leaves loki's default": {lookback: ptr(time.Duration(0)), wantNone: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rec := &queryRecorder{query: map[string]url.Values{}}
			srv := httptest.NewServer(rec.handler())
			defer srv.Close()

			c, err := catalog.NewLokiClient(srv.URL, nil, nil)
			if err != nil {
				t.Fatalf("NewLokiClient: %v", err)
			}
			c.Now = func() time.Time { return now }
			if tc.lookback != nil {
				c.Lookback = *tc.lookback
			}
			if _, err := c.LabelNames(context.Background()); err != nil {
				t.Fatalf("LabelNames: %v", err)
			}
			if _, err := c.LabelValues(context.Background(), "namespace"); err != nil {
				t.Fatalf("LabelValues: %v", err)
			}

			for _, path := range []string{"/loki/api/v1/labels", "/loki/api/v1/label/namespace/values"} {
				q := rec.query[path]
				if tc.wantNone {
					if q.Has("start") || q.Has("end") {
						t.Fatalf("%s: got start=%q end=%q, want neither", path, q.Get("start"), q.Get("end"))
					}
					continue
				}
				if got, want := q.Get("start"), strconv.FormatInt(tc.wantStart.UnixNano(), 10); got != want {
					t.Fatalf("%s: start=%s, want %s", path, got, want)
				}
				if got, want := q.Get("end"), strconv.FormatInt(now.UnixNano(), 10); got != want {
					t.Fatalf("%s: end=%s, want %s", path, got, want)
				}
			}
		})
	}
}

func ptr[T any](v T) *T { return &v }
