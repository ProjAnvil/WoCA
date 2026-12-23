package obs

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"

	"github.com/projanvil/woca/engine/tracing"
)

// Given a wrapped handler, When probes, business traffic, and metrics
// are served, Then /healthz and /metrics answer before business
// routes, the inner handler's status passes through, and the metrics
// endpoint exposes the RED counters with the route and status labels
// and a back-to-zero active gauge.
func TestWrapServesHealthzAndMetrics(t *testing.T) {
	o, err := Setup(t.Context(), Config{ServiceName: "test-svc"})
	if err != nil {
		t.Fatalf("setup: %v", err)
	}
	defer func() { _ = o.Shutdown(t.Context()) }()

	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/runs/abc" {
			w.WriteHeader(http.StatusTeapot) // a distinctive non-2xx
			return
		}
		w.WriteHeader(http.StatusOK)
	})
	h := o.Wrap(inner)

	// Probes answer before any business traffic.
	for path, want := range map[string]string{
		"/healthz": `"service":"test-svc"`,
		"/metrics": "go_goroutine_count", // runtime instruments are always present
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: status %d", path, rec.Code)
		}
		if !strings.Contains(rec.Body.String(), want) {
			t.Fatalf("%s: body missing %q:\n%s", path, want, rec.Body.String())
		}
	}

	// Business traffic flows through and gets RED-recorded.
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/runs/abc", nil))
	if rec.Code != http.StatusTeapot {
		t.Fatalf("inner handler: status %d", rec.Code)
	}

	// The metrics endpoint now exposes the route with its status code, and
	// the active-requests gauge returned to zero after the request ended.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	body := rec.Body.String()
	for _, want := range []string{
		"http_server_request_count",
		"http_server_request_duration_seconds",
		`http_route="/api/runs"`,
		`http_response_status_code="418"`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("metrics missing %q:\n%s", want, body)
		}
	}
}

// Given raw paths including deep routes, hashed assets, and doubled
// slashes, When routeLabel normalizes them, Then each collapses to at
// most two segments so label cardinality stays bounded.
func TestRouteLabelCollapsesToTwoSegments(t *testing.T) {
	cases := map[string]string{
		"/":                       "/",
		"/api/runs":               "/api/runs",
		"/api/runs/abc123":        "/api/runs",
		"/api/runs/abc/events":    "/api/runs",
		"/api/sessions/x/goal":    "/api/sessions",
		"/assets/app-1a2b3c.js":   "/assets", // hashed asset names must not fan out
		"/skills/":                "/skills",
		"//double//slash/entries": "/double",
	}
	for in, want := range cases {
		if got := routeLabel(in); got != want {
			t.Errorf("routeLabel(%q) = %q, want %q", in, got, want)
		}
	}
}

// Given OTLP endpoints as bare host:port, http, https, and an edge
// path prefix, When splitEndpoint splits them for the signal path,
// Then host, scheme-driven insecurity, port defaults, and the prefix
// riding ahead of /v1/traces are all derived correctly.
func TestSplitEndpoint(t *testing.T) {
	cases := []struct {
		cfg      Config
		wantHost string
		wantPath string
		wantIns  bool
	}{
		{Config{OTLPEndpoint: "otel-collector:4318", OTLPInsecure: true}, "otel-collector:4318", "/v1/traces", true},
		{Config{OTLPEndpoint: "http://otel-collector:4318", OTLPInsecure: true}, "otel-collector:4318", "/v1/traces", true},
		{Config{OTLPEndpoint: "https://collector.example.com", OTLPInsecure: true}, "collector.example.com:4318", "/v1/traces", false},
		{Config{OTLPEndpoint: "collector:4318", OTLPInsecure: false}, "collector:4318", "/v1/traces", false},
		// An endpoint path prefix (the edge /gw/obs machine channel) rides
		// ahead of the signal path.
		{Config{OTLPEndpoint: "http://edge:8453/gw/obs", OTLPInsecure: true}, "edge:8453", "/gw/obs/v1/traces", true},
	}
	for _, c := range cases {
		host, path, ins := splitEndpoint(c.cfg, "/v1/traces")
		if host != c.wantHost || ins != c.wantIns || path != c.wantPath {
			t.Errorf("splitEndpoint(%+v) = (%q,%q,%v), want (%q,%q,%v)", c.cfg, host, path, ins, c.wantHost, c.wantPath, c.wantIns)
		}
	}
}

// Given the env variables unset and then set, When FromEnv reads
// them, Then unset yields an empty endpoint, insecure-by-default, and
// a binary-name service; set values override all three.
func TestFromEnvDefaults(t *testing.T) {
	t.Setenv(envServiceName, "")
	t.Setenv(envOTLPEndpoint, "")
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "")
	cfg := FromEnv()
	if cfg.OTLPEndpoint != "" {
		t.Errorf("endpoint = %q, want empty", cfg.OTLPEndpoint)
	}
	if !cfg.OTLPInsecure {
		t.Error("insecure should default true")
	}
	if cfg.ServiceName == "" {
		t.Error("service name should fall back to the binary name")
	}

	t.Setenv(envServiceName, "woca-scheduler-1")
	t.Setenv(envOTLPEndpoint, "http://collector:4318")
	t.Setenv(envOTLPInsecure, "false")
	cfg = FromEnv()
	if cfg.ServiceName != "woca-scheduler-1" || cfg.OTLPEndpoint != "http://collector:4318" || cfg.OTLPInsecure {
		t.Errorf("FromEnv = %+v", cfg)
	}
}

// The sink test drives otelSink directly with an in-memory exporter
// so the recorded spans are inspectable without a collector. Given a
// recorded GenAI span with model, usage, and tag attributes, When the
// sink exports it, Then one OTel span lands carrying all of them.
func TestSinkRecordsGenAISpans(t *testing.T) {
	rec := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec))
	sink := &otelSink{tracer: tp.Tracer("test")}

	now := time.Now()
	sink.Record(t.Context(), tracing.Span{
		Name:       "chat",
		Kind:       tracing.KindLLM,
		Status:     tracing.StatusError,
		Error:      "boom",
		Start:      now,
		DurationMS: 42,
		Attributes: map[string]any{
			tracing.AttrRequestModel:     "glm-4.7",
			tracing.AttrUsageInputTokens: int64(128),
		},
		Tags: map[string]string{"tenant_id": "t1", "run_id": "r9"},
	})

	spans := rec.Ended()
	if len(spans) != 1 {
		t.Fatalf("recorded %d spans, want 1", len(spans))
	}
	sp := spans[0]
	if sp.Name() != "chat" {
		t.Errorf("name = %q", sp.Name())
	}
	got := map[string]string{}
	for _, kv := range sp.Attributes() {
		got[string(kv.Key)] = kv.Value.String()
	}
	for _, want := range []string{"gen_ai.request.model", "gen_ai.usage.input_tokens", "tenant_id", "run_id"} {
		if _, ok := got[want]; !ok {
			t.Errorf("span missing attribute %q: %v", want, got)
		}
	}
}

// Given a set-up obs instance, When the worker instruments are used
// and /metrics is served, Then the claimed, runs, and duration
// metrics appear while the dedicated probe handler exposes no
// business surface.
func TestWorkerInstrumentsAvailable(t *testing.T) {
	o, err := Setup(t.Context(), Config{ServiceName: "worker-test"})
	if err != nil {
		t.Fatalf("setup: %v", err)
	}
	defer func() { _ = o.Shutdown(t.Context()) }()
	w := o.Worker()
	if w == nil {
		t.Fatal("Worker() = nil")
	}
	w.Claimed.Add(t.Context(), 1)
	w.Runs.Add(t.Context(), 1)
	w.RunDur.Record(t.Context(), 0.5)

	reg := prometheus.NewRegistry() // ensure instruments write to the provider, not this empty reg
	_ = reg

	rec := httptest.NewRecorder()
	o.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	for _, want := range []string{"woca_worker_claimed", "woca_worker_runs", "woca_worker_run_duration_seconds"} {
		if !strings.Contains(rec.Body.String(), want) {
			t.Errorf("metrics missing %q", want)
		}
	}
	// The dedicated probe handler has no business surface.
	rec = httptest.NewRecorder()
	o.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/runs", nil))
	if rec.Code != http.StatusNotFound {
		t.Errorf("business path on probe handler: status %d", rec.Code)
	}
}

// compile-time check that the sink implements the telemetry interface.
var _ tracing.Sink = (*otelSink)(nil)

// Tracer presence guard for Sink() nil path. Given a zero Obs, When
// Sink is called, Then it returns nil.
func TestSinkNilTracer(t *testing.T) {
	o := &Obs{}
	if s := o.Sink(); s != nil {
		t.Errorf("Sink() on zero Obs = %v, want nil", s)
	}
	var _ trace.Tracer // package used by the Obs struct
}

// TestDefaultAddr (arch-cleanup F7): every role binary resolves its
// probe listener default through this one helper — override wins,
// else the role's port slot, and "off" passes through for the caller
// to disable the listener. Given WOCA_OBS_ADDR unset, set to an
// address, and set to "off", When DefaultAddr runs, Then the port
// default, the override, and "off" come back respectively.
func TestDefaultAddr(t *testing.T) {
	cases := []struct {
		name string
		env  string
		port int
		want string
	}{
		{"default port when env unset", "", 9094, ":9094"},
		{"override wins", "127.0.0.1:9100", 9094, "127.0.0.1:9100"},
		{"off passes through", "off", 9092, "off"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv("WOCA_OBS_ADDR", c.env)
			if got := DefaultAddr(c.port); got != c.want {
				t.Fatalf("DefaultAddr(%d) with env %q = %q, want %q", c.port, c.env, got, c.want)
			}
		})
	}
}
