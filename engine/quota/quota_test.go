package quota

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const fixture = `{"code":200,"msg":"Operation successful","data":{
	"level":"pro",
	"limits":[
		{"type":"TOKENS_LIMIT","unit":3,"number":5,"percentage":42,"nextResetTime":1779792169974},
		{"type":"TOKENS_LIMIT","unit":6,"number":1,"percentage":15,"nextResetTime":4102444800000},
		{"type":"TIME_LIMIT","unit":5,"number":30,"percentage":3}
	]
},"success":true}`

// Given GLM monitor hosts and non-monitor bases, When monitorEndpoint
// maps them, Then coding-paas bases yield the quota/limit URL and other
// providers (anthropic, empty) report not-ok.
func TestMonitorEndpoint(t *testing.T) {
	cases := []struct {
		base string
		want string
		ok   bool
	}{
		{"https://open.bigmodel.cn/api/coding/paas/v4", "https://open.bigmodel.cn/api/monitor/usage/quota/limit", true},
		{"https://api.z.ai/api/coding/paas/v4", "https://api.z.ai/api/monitor/usage/quota/limit", true},
		{"https://api.anthropic.com", "", false},
		{"", "", false},
	}
	for _, c := range cases {
		got, ok := monitorEndpoint(c.base)
		if ok != c.ok || got != c.want {
			t.Errorf("monitorEndpoint(%q) = %q,%v want %q,%v", c.base, got, ok, c.want, c.ok)
		}
	}
}

// Given an endpoint serving the GLM fixture under a raw-key Authorization
// header, When fetchEndpoint runs and Format renders, Then the info is
// available at level "pro" with 5h/weekly/mcp windows at 42/15/3%, unknown
// kinds map to nil, and the text shows remaining percentages.
func TestFetchParsesWindows(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "sk-test" {
			t.Errorf("Authorization = %q, want raw key sk-test", got)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(fixture))
	}))
	defer srv.Close()

	info, err := fetchEndpoint(t.Context(), srv.URL, "sk-test", srv.Client())
	if err != nil {
		t.Fatalf("fetchEndpoint: %v", err)
	}
	if !info.Available {
		t.Fatalf("expected available, reason=%q", info.Reason)
	}
	if info.Level != "pro" {
		t.Errorf("level = %q, want pro", info.Level)
	}
	if len(info.Windows) != 3 {
		t.Fatalf("windows = %+v, want 3", info.Windows)
	}
	if w := info.WindowOf("5h"); w == nil || w.UsedPercent != 42 {
		t.Errorf("5h window = %+v", w)
	}
	if w := info.WindowOf("weekly"); w == nil || w.UsedPercent != 15 {
		t.Errorf("weekly window = %+v", w)
	}
	if w := info.WindowOf("mcp"); w == nil || w.UsedPercent != 3 {
		t.Errorf("mcp window = %+v", w)
	}
	if info.WindowOf("nope") != nil {
		t.Error("WindowOf(nope) should be nil")
	}

	out := Format(info)
	for _, want := range []string{"pro", "5h", "weekly", "58.0%", "85.0%"} {
		if !strings.Contains(out, want) {
			t.Errorf("Format output missing %q:\n%s", want, out)
		}
	}
}

// Given non-GLM providers, missing keys, custom gateways, and an in-band
// failure envelope (HTTP 200, success=false), When Fetch/fetchEndpoint
// run, Then each yields an unavailable info with a reason and no error.
func TestFetchUnavailableVariants(t *testing.T) {
	// Unknown provider and missing key report unavailable, not an error.
	info, err := Fetch(t.Context(), "", "https://api.anthropic.com", "k", nil)
	if err != nil || info.Available {
		t.Errorf("non-GLM provider: info=%+v err=%v", info, err)
	}
	info, err = Fetch(t.Context(), "glm", "https://open.bigmodel.cn/api/coding/paas/v4", "", nil)
	if err != nil || info.Available || info.Reason == "" {
		t.Errorf("missing key: info=%+v err=%v", info, err)
	}
	// Custom gateways have no quota endpoints.
	info, err = Fetch(t.Context(), "deepseek", "https://gw.example.com/v1", "k", nil)
	if err != nil || info.Available || info.Reason == "" {
		t.Errorf("deepseek gateway: info=%+v err=%v", info, err)
	}
	info, err = Fetch(t.Context(), "anthropic", "https://gw.example.com", "", nil)
	if err != nil || info.Available || info.Reason == "" {
		t.Errorf("anthropic gateway: info=%+v err=%v", info, err)
	}
	info, err = Fetch(t.Context(), "openai", "https://gw.example.com/v1", "", nil)
	if err != nil || info.Available || info.Reason == "" {
		t.Errorf("openai gateway: info=%+v err=%v", info, err)
	}

	// In-band failure envelope (HTTP 200, success=false).
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"code":401,"msg":"Unauthorized","data":null,"success":false}`))
	}))
	defer srv.Close()
	info, err = fetchEndpoint(t.Context(), srv.URL, "k", srv.Client())
	if err != nil {
		t.Fatalf("fetchEndpoint: %v", err)
	}
	if info.Available || info.Reason != "Unauthorized" {
		t.Errorf("failure envelope: info=%+v", info)
	}
}

// Given a stubbed DeepSeek /user/balance endpoint requiring Bearer auth,
// When fetchDeepSeekBalance runs, Then the balance info is available as
// "CNY 110.35" and Format renders "Account balance: CNY 110.35".
func TestDeepSeekBalance(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/user/balance" {
			t.Errorf("path = %q", r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer sk-ds" {
			t.Errorf("Authorization = %q", got)
		}
		_, _ = w.Write([]byte(`{"is_available":true,"balance_infos":[` +
			`{"currency":"CNY","total_balance":"110.35","granted_balance":"10.00","topped_up_balance":"100.35"}]}`))
	}))
	defer srv.Close()
	orig := deepSeekBalanceURL
	deepSeekBalanceURL = srv.URL + "/user/balance"
	defer func() { deepSeekBalanceURL = orig }()

	info, err := fetchDeepSeekBalance(t.Context(), "", "sk-ds", srv.Client())
	if err != nil {
		t.Fatalf("fetchDeepSeekBalance: %v", err)
	}
	if !info.Available || info.Type != TypeBalance || info.Balance != "CNY 110.35" {
		t.Errorf("info = %+v", info)
	}
	if out := Format(info); !strings.Contains(out, "Account balance: CNY 110.35") {
		t.Errorf("Format = %q", out)
	}
}

// Given OAuth usage payloads where utilization may be a fraction or a
// percent and resets may be RFC3339 or epoch millis, When asPercent and
// parseResetMS normalize them, Then fractions scale to percent, percents
// pass through, and both reset spellings convert to epoch millis.
func TestOAuthWindowParsing(t *testing.T) {
	// Reset timestamps arrive as RFC3339 strings; utilization as a fraction.
	var env struct {
		Windows map[string]struct {
			Utilization any `json:"utilization"`
			ResetsAt    any `json:"resets_at"`
		} `json:"windows"`
	}
	payload := `{"windows":{"five_hour":{"utilization":0.42,"resets_at":"2026-08-16T12:00:00Z"},
		"seven_day":{"utilization":15,"resets_at":1779792169974}}}`
	if err := json.Unmarshal([]byte(payload), &env); err != nil {
		t.Fatal(err)
	}
	if got := asPercent(env.Windows["five_hour"].Utilization); got != 42 {
		t.Errorf("fraction utilization = %v, want 42", got)
	}
	if got := asPercent(env.Windows["seven_day"].Utilization); got != 15 {
		t.Errorf("percent utilization = %v, want 15", got)
	}
	if ms := parseResetMS(env.Windows["seven_day"].ResetsAt); ms != 1779792169974 {
		t.Errorf("epoch-ms reset = %d", ms)
	}
	if ms := parseResetMS(env.Windows["five_hour"].ResetsAt); ms <= 0 {
		t.Errorf("RFC3339 reset = %d", ms)
	}
}

// Given base URLs and host targets, When hostMatches checks them,
// Then matching hosts and scheme-less bases pass while lookalike
// subdomains, empty bases, and other hosts fail.
func TestHostMatches(t *testing.T) {
	cases := []struct {
		base   string
		target string
		want   bool
	}{
		{"https://api.z.ai/api/coding/paas/v4", "z.ai", true},
		{"https://open.bigmodel.cn/v4", "bigmodel.cn", true},
		{"https://evil-z.ai.example.com/v4", "z.ai", false},
		{"https://z.ai.false.com/v4", "z.ai", false},
		{"api.z.ai", "z.ai", true}, // scheme-less
		{"", "z.ai", false},        // empty
		{"https://x.cn", "bigmodel.cn", false},
	}
	for _, c := range cases {
		if got := hostMatches(c.base, c.target); got != c.want {
			t.Errorf("hostMatches(%q, %q) = %v, want %v", c.base, c.target, got, c.want)
		}
	}
}

// Given Fetch calls across providers and hosts (monitor host without a
// key, unknown providers without a monitor host), When dispatch runs,
// Then each returns an unavailable info with a reason and no error.
func TestFetchDispatch(t *testing.T) {
	ctx := t.Context()

	// Empty/glm provider with a monitor host and no key.
	info, err := Fetch(ctx, "", "https://open.bigmodel.cn/api/anthropic", "", nil)
	if err != nil || info.Available || info.Reason == "" {
		t.Fatalf("glm no key = %+v %v", info, err)
	}
	// Unknown provider without a monitor host.
	for _, p := range []string{"glm", "", "other"} {
		info, err := Fetch(ctx, p, "https://example.com", "", nil)
		if err != nil || info.Available || info.Reason == "" {
			t.Fatalf("Fetch(%q) = %+v %v", p, info, err)
		}
	}
}

// Given unavailable, balance, over-cap plan, and plain plan infos plus
// raw helper inputs, When Format, windowLabel, parseResetMS, and
// asPercent run, Then each renders/normalizes as expected, including
// "resets soon" for imminent resets and zero for unusable values.
func TestFormatAndHelpers(t *testing.T) {
	if got := Format(Info{Available: false, Reason: "no endpoint"}); !strings.Contains(got, "plan quota unavailable") {
		t.Fatalf("unavailable format = %q", got)
	}
	if got := Format(Info{Available: true, Type: TypeBalance, Balance: "CNY 1.00"}); !strings.Contains(got, "Account balance: CNY 1.00") {
		t.Fatalf("balance format = %q", got)
	}
	plan := Format(Info{
		Available: true,
		Level:     "max",
		Windows: []Window{
			{Kind: "5h", UsedPercent: 120, NextResetMS: time.Now().Add(time.Hour).UnixMilli()},
			{Kind: "weekly", UsedPercent: 30},
			{Kind: "mcp", UsedPercent: 10, NextResetMS: time.Now().Add(-time.Hour).UnixMilli()},
		},
	})
	if !strings.Contains(plan, "GLM Coding Plan (max)") || !strings.Contains(plan, "0.0% (used 120.0%") || !strings.Contains(plan, ", resets soon") {
		t.Fatalf("plan format = %q", plan)
	}
	plain := Format(Info{Available: true, Windows: []Window{{Kind: "5h", UsedPercent: 50}}})
	if !strings.Contains(plain, "Remaining plan quota") {
		t.Fatalf("plain format = %q", plain)
	}

	for _, c := range []struct {
		kind, want string
	}{{"5h", "5h"}, {"weekly", "weekly"}, {"mcp", "MCP"}, {"x", "x"}} {
		if got := windowLabel(c.kind); got != c.want {
			t.Errorf("windowLabel(%q) = %q", c.kind, got)
		}
	}

	// parseResetMS spellings.
	if parseResetMS("2026-08-17T12:00:00Z") == 0 {
		t.Error("RFC3339 should parse")
	}
	if parseResetMS("2026-08-17T12:00:00+0800") == 0 {
		t.Error("no-colon offset should parse")
	}
	if parseResetMS("2026-08-17 12:00:00") == 0 {
		t.Error("space layout should parse")
	}
	if parseResetMS("garbage") != 0 || parseResetMS(42) != 0 || parseResetMS(nil) != 0 {
		t.Error("unusable values should be zero")
	}
	if got := parseResetMS(1_700_000_000.0); got != 1_700_000_000_000 {
		t.Errorf("epoch seconds = %d", got)
	}
	if got := parseResetMS(1_700_000_000_000.0); got != 1_700_000_000_000 {
		t.Errorf("epoch millis = %d", got)
	}
	if parseResetMS(-5.0) != 0 || parseResetMS(0.0) != 0 {
		t.Error("non-positive should be zero")
	}

	if asPercent(0.42) != 42 || asPercent(87.5) != 87.5 || asPercent("x") != 0 || asPercent(1) != 0 || asPercent(1.0) != 100 {
		t.Error("asPercent")
	}
}

// Given every provider name including unknown and empty ones, When
// unavailableReason is called, Then a non-empty reason is returned.
func TestUnavailableReasonAllProviders(t *testing.T) {
	for _, p := range []string{"anthropic", "openai", "glm", "", "mystery"} {
		if got := unavailableReason(p); got == "" {
			t.Errorf("unavailableReason(%q) empty", p)
		}
	}
}
