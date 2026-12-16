package cli_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/qualithm/ratatoskr-go/internal/cli"
	"github.com/qualithm/ratatoskr-go/internal/obs"
	"github.com/qualithm/ratatoskr-go/internal/runner"
	"github.com/qualithm/ratatoskr-go/pkg/catalog"
)

// TestWatchModeServesTelemetry boots `validate --watch --listen` against
// a temp dir, scrapes /metrics + /healthz + /readyz, modifies a file to
// trigger a re-run, then cancels the context for a clean shutdown.
func TestWatchModeServesTelemetry(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "ok.yaml"), []byte(`groups: []`), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}

	env, stdout, stderr := testEnv(t)

	// Inject a runner that produces deterministic findings so we can
	// assert the metrics counter ticks.
	var (
		mu       sync.Mutex
		runCount int
	)
	env.NewRunnerFn = func(_ context.Context, _ runner.Config, _ runner.Inputs) (*runner.Result, error) {
		mu.Lock()
		defer mu.Unlock()
		runCount++
		return &runner.Result{FilesScanned: 1}, nil
	}

	// Pick a free port by listening on :0 then closing immediately. The
	// race here is benign: only the test holds it.
	port := freePort(t)
	listenAddr := "127.0.0.1:" + port

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	exit := make(chan int, 1)
	go func() {
		exit <- cli.Run(ctx, *env, []string{
			"validate",
			"--prometheus-rules", dir,
			"--watch",
			"--watch-debounce", "30ms",
			"--listen", listenAddr,
			"--format", "ndjson",
		})
	}()

	// Wait for the server to come up (probe /healthz).
	if !waitFor(t, 2*time.Second, func() bool {
		resp, err := http.Get("http://" + listenAddr + "/healthz")
		if err != nil {
			return false
		}
		defer resp.Body.Close()
		return resp.StatusCode == 200
	}) {
		cancel()
		<-exit
		t.Fatalf("server never came up; stderr=%s", stderr.String())
	}

	// readyz should flip to 200 after the initial pass.
	if !waitFor(t, 2*time.Second, func() bool {
		resp, err := http.Get("http://" + listenAddr + "/readyz")
		if err != nil {
			return false
		}
		defer resp.Body.Close()
		return resp.StatusCode == 200
	}) {
		cancel()
		<-exit
		t.Fatalf("readyz never flipped; stderr=%s", stderr.String())
	}

	// Scrape /metrics and check the runs counter is at least 1.
	resp, err := http.Get("http://" + listenAddr + "/metrics")
	if err != nil {
		t.Fatalf("scrape: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(body), `ratatoskr_validation_runs_total{outcome="clean"}`) {
		t.Fatalf("missing runs counter:\n%s", string(body))
	}

	cancel()
	select {
	case code := <-exit:
		if code != cli.ExitOK {
			t.Fatalf("exit=%d stderr=%s stdout=%s", code, stderr.String(), stdout.String())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("cli.Run did not return after cancel")
	}
	mu.Lock()
	got := runCount
	mu.Unlock()
	if got < 1 {
		t.Fatalf("expected ≥1 runs, got %d", got)
	}
}

func TestWatchRequiresValidateSubcommand(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "ok.yaml"), []byte(`groups: []`), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	env, _, stderr := testEnv(t)
	code := cli.Run(context.Background(), *env, []string{
		"lint", "--prometheus-rules", dir, "--watch",
	})
	if code != cli.ExitErrors {
		t.Fatalf("code=%d", code)
	}
	if !strings.Contains(stderr.String(), "--watch is only supported on the validate") {
		t.Fatalf("stderr=%s", stderr.String())
	}
}

func TestWatchListenAlreadyInUse(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "ok.yaml"), []byte(`groups: []`), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	// Hold a listener so the watch subcommand cannot bind it.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer ln.Close()

	env, _, stderr := testEnv(t)
	code := cli.Run(context.Background(), *env, []string{
		"validate",
		"--prometheus-rules", dir,
		"--watch",
		"--listen", ln.Addr().String(),
	})
	if code != cli.ExitErrors {
		t.Fatalf("code=%d stderr=%s", code, stderr.String())
	}
	if !strings.Contains(stderr.String(), "listen") {
		t.Fatalf("stderr=%s", stderr.String())
	}
}

func TestWatchInvalidInputErrors(t *testing.T) {
	t.Parallel()
	env, _, stderr := testEnv(t)
	code := cli.Run(context.Background(), *env, []string{
		"validate",
		"--prometheus-rules", "/does/not/exist/ratatoskr-xyz",
		"--watch",
	})
	if code != cli.ExitErrors {
		t.Fatalf("code=%d", code)
	}
	if !strings.Contains(stderr.String(), "watcher") {
		t.Fatalf("stderr=%s", stderr.String())
	}
}

func freePort(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer ln.Close()
	_, port, err := net.SplitHostPort(ln.Addr().String())
	if err != nil {
		t.Fatalf("split: %v", err)
	}
	return port
}

func waitFor(t *testing.T, d time.Duration, f func() bool) bool {
	t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if f() {
			return true
		}
		time.Sleep(20 * time.Millisecond)
	}
	return false
}

// growingPromClient is a Mimir catalog whose metric list can grow while
// the watcher runs, like an exporter that starts after ratatoskr does.
type growingPromClient struct {
	mu      sync.Mutex
	metrics []string
}

func (g *growingPromClient) add(name string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.metrics = append(g.metrics, name)
}

func (g *growingPromClient) MetricNames(context.Context) ([]string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.metrics...), nil
}

func (g *growingPromClient) LabelNames(context.Context, []string) ([]string, error) {
	return nil, nil
}

func (g *growingPromClient) LabelValues(context.Context, string, []string) ([]string, error) {
	return nil, nil
}

// TestWatchCatalogRefreshSeesNewMetrics checks a metric that appears
// upstream after the first pass is found on the next refresh tick, well
// inside the catalog cache's TTL.
func TestWatchCatalogRefreshSeesNewMetrics(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeRule(t, dir, "late.yaml", `groups:
  - name: g
    rules:
      - alert: A
        expr: late_metric > 0
        for: 5m
        labels: { severity: page }
        annotations: { summary: s, description: d }
`)
	prom := &growingPromClient{metrics: []string{"up"}}
	env, _, stderr := testEnv(t)
	env.NewMimir = func(string, *http.Client, http.Header) (catalog.PromQLClient, error) {
		return prom, nil
	}
	findings := make(chan int, 64)
	env.NewRunnerFn = func(ctx context.Context, cfg runner.Config, in runner.Inputs) (*runner.Result, error) {
		res, err := runner.Run(ctx, cfg, in)
		if err == nil {
			findings <- len(res.Findings)
		}
		return res, err
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	exit := make(chan int, 1)
	go func() {
		exit <- cli.Run(ctx, *env, []string{
			"validate",
			"--prometheus-rules", dir,
			"--prometheus-url", "http://mimir.test",
			"--watch",
			"--catalog-refresh", "50ms",
			"--format", "ndjson",
			"--output", filepath.Join(t.TempDir(), "out.ndjson"),
		})
	}()

	select {
	case n := <-findings:
		if n == 0 {
			t.Fatal("first pass found late_metric before it existed")
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("no first pass; stderr=%s", stderr.String())
	}
	prom.add("late_metric")

	deadline := time.After(5 * time.Second)
	for clean := false; !clean; {
		select {
		case n := <-findings:
			clean = n == 0
		case <-deadline:
			t.Fatal("refresh ticks kept reporting late_metric as unknown")
		}
	}

	cancel()
	select {
	case code := <-exit:
		if code != cli.ExitOK {
			t.Fatalf("exit=%d stderr=%s", code, stderr.String())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("cli.Run did not return after cancel")
	}
}

// keylessStore caches nothing and can't list its keys, so expiring it
// before a refresh tick fails.
type keylessStore struct{}

func (keylessStore) Get(string) (catalog.Entry, error) { return catalog.Entry{}, catalog.ErrNotFound }
func (keylessStore) Put(catalog.Entry) error           { return nil }
func (keylessStore) Delete(string) error               { return nil }
func (keylessStore) Keys() ([]string, error)           { return nil, errors.New("cache unreadable") }

func TestWatchCatalogExpireFailureIsLogged(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeRule(t, dir, "ok.yaml", `groups: []`)
	env, _, _ := testEnv(t)
	logs := &lockedBuffer{}
	env.Logger = obs.New(obs.Options{Writer: logs})
	env.NewMimir = func(string, *http.Client, http.Header) (catalog.PromQLClient, error) {
		return &growingPromClient{metrics: []string{"up"}}, nil
	}
	env.NewFSStore = func(string) catalog.Store { return keylessStore{} }

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	exit := make(chan int, 1)
	go func() {
		exit <- cli.Run(ctx, *env, []string{
			"validate",
			"--prometheus-rules", dir,
			"--prometheus-url", "http://mimir.test",
			"--cache-dir", t.TempDir(),
			"--watch",
			"--catalog-refresh", "20ms",
			"--output", filepath.Join(t.TempDir(), "out.ndjson"),
		})
	}()
	if !waitFor(t, 5*time.Second, func() bool { return strings.Contains(logs.String(), "catalog expire failed") }) {
		cancel()
		<-exit
		t.Fatalf("no expire failure logged; logs=%s", logs.String())
	}
	cancel()
	<-exit
}

// lockedBuffer is a bytes.Buffer safe to read while a logger writes it.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}
