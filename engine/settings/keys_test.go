package settings

import (
	"slices"
	"strings"
	"testing"
)

// Given every valid key/value pair plus a sweep of invalid ones, When
// Apply populates Settings, Then all valid scalars, bools, enums, and
// JSON lists land in the struct and every invalid value (bad enum,
// out-of-range number, secret key, non-JSON list, unknown key) errors.
func TestApplyAllKeysAndErrors(t *testing.T) {
	valid := [][2]string{
		{KeyProvider, "anthropic"},
		{KeyModel, "gpt-4o"},
		{KeyMaxTokens, "4096"},
		{KeyTemperature, "0.5"},
		{KeyThinkingBudget, "2048"},
		{KeyAnthropicBaseURL, "http://a"},
		{KeyOpenAIBaseURL, "http://o"},
		{KeyClaudeSkills, `["a","b"]`},
		{KeyClaudeMCP, `["m"]`},
		{KeyBuiltinPlugins, `["browser"]`},
		{KeyDisabledPlugins, `["toolkit"]`},
		{KeyCheckpoint, "file"},
		{KeyCheckpointDir, "/tmp/ck"},
		{KeyMemoryEngine, "none"},
		{KeyLadyMDBPath, "/tmp/ladym.db"},
		{KeyLadyMEmbedding, "openai"},
		{KeyLadyMEmbeddingModel, "text-embedding-3-small"},
		{KeyLadyMEmbeddingBaseURL, "http://e"},
		{KeyLadyMLLM, "none"},
		{KeyLadyMAutoRetain, "true"},
		{KeyLadyMTopK, "12"},
		{KeyLadyMSystem2, "false"},
		{KeyLadyMSystem2Interval, "120"},
		{KeyDebugLog, "true"},
		{KeySubagentsOverCap, "queue"},
		{KeyModelsMaxConcurrent, "8"},
		{KeyWorkflowsEnabled, "false"},
		{KeyWorkflowsMaxAgents, "16"},
		{KeyWorkflowsQueueDepth, "512"},
	}
	cfg := Settings{}
	for _, kv := range valid {
		if err := Apply(&cfg, kv[0], kv[1]); err != nil {
			t.Fatalf("Apply(%s) = %v", kv[0], err)
		}
	}
	if cfg.Provider != "anthropic" || cfg.Model != "gpt-4o" || cfg.MaxTokens != 4096 || cfg.Temperature != 0.5 {
		t.Fatalf("cfg scalars = %+v", cfg)
	}
	if cfg.ThinkingBudget != 2048 || cfg.CheckpointBackend != "file" {
		t.Fatalf("cfg backends = %+v", cfg)
	}
	if cfg.MemoryEngine != "none" || cfg.LadyMEmbedding != "openai" || cfg.LadyMLLM != "none" {
		t.Fatalf("cfg memory = %+v", cfg)
	}
	if !cfg.LadyMAutoRetain || cfg.LadyMSystem2 || !cfg.DebugLog {
		t.Fatalf("cfg bools = %+v", cfg)
	}
	if cfg.LadyMTopK != 12 || cfg.LadyMSystem2Interval != 120 {
		t.Fatalf("cfg ladym = %+v", cfg)
	}
	if cfg.SubagentsOverCap != "queue" || cfg.ModelsMaxConcurrent != 8 || cfg.WorkflowsEnabled {
		t.Fatalf("cfg workflow/concurrency = %+v", cfg)
	}
	if cfg.WorkflowsMaxAgents != 16 || cfg.WorkflowsQueueDepth != 512 {
		t.Fatalf("cfg workflow limits = %+v", cfg)
	}
	if len(cfg.ClaudeSkills) != 2 || len(cfg.ClaudeMCP) != 1 || len(cfg.BuiltinPlugins) != 1 || len(cfg.DisabledPlugins) != 1 {
		t.Fatalf("cfg lists = %+v", cfg)
	}

	invalid := [][2]string{
		{KeyProvider, "nope"},
		{KeyMaxTokens, "-3"},
		{KeyMaxTokens, "abc"},
		{KeyTemperature, "3"},
		{KeyTemperature, "x"},
		{KeyThinkingBudget, "-1"},
		{KeyThinkingBudget, "99999"},
		{KeyAnthropicAPIKey, "secret"},
		{KeyOpenAIAPIKey, "secret"},
		{KeyPostgresURL, "postgres://x"},
		{KeyLadyMEmbeddingAPIKey, "secret"},
		{KeyClaudeSkills, "not json"},
		{KeyClaudeMCP, "not json"},
		{KeyBuiltinPlugins, "not json"},
		{KeyDisabledPlugins, "not json"},
		{KeyCheckpoint, "bamboo"},
		{KeyMemoryEngine, "bamboo"},
		{KeyLadyMEmbedding, "bamboo"},
		{KeyLadyMLLM, "bamboo"},
		{KeyLadyMAutoRetain, "maybe"},
		{KeyLadyMTopK, "0"},
		{KeyLadyMTopK, "99"},
		{KeyLadyMSystem2, "maybe"},
		{KeyLadyMSystem2Interval, "10"},
		{KeyDebugLog, "maybe"},
		{KeySubagentsOverCap, "wait"},
		{KeyModelsMaxConcurrent, "129"},
		{KeyModelsMaxConcurrent, "-1"},
		{KeyWorkflowsMaxAgents, "0"},
		{KeyWorkflowsQueueDepth, "0"},
		{KeyWorkflowsQueueDepth, "5000"},
		{KeyWorkflowsEnabled, "maybe"},
		{"no-such-key", "x"},
	}
	for _, kv := range invalid {
		if err := Apply(&Settings{}, kv[0], kv[1]); err == nil {
			t.Errorf("Apply(%s, %q) should fail", kv[0], kv[1])
		}
	}
}

// Given the registered key names, When KeyHelp runs, Then every key has
// real help text and an unknown key reports "unknown key".
func TestKeyHelpAndNames(t *testing.T) {
	names := KeyNames()
	if len(names) == 0 {
		t.Fatal("no key names")
	}
	for _, k := range names {
		h := KeyHelp(k)
		if h == "" || h == "unknown key" {
			t.Errorf("KeyHelp(%s) = %q", k, h)
		}
	}
	if KeyHelp("nope") != "unknown key" {
		t.Error("unknown key help")
	}
}

// Given API-key and connection-string keys plus a plain one, When
// SecretFor classifies them, Then the secrets are flagged and the model
// key is not.
func TestSecretFor(t *testing.T) {
	for _, k := range []string{KeyAnthropicAPIKey, KeyOpenAIAPIKey, KeyPostgresURL, KeyLadyMEmbeddingAPIKey} {
		if _, ok := SecretFor(k); !ok {
			t.Errorf("%s should be a secret", k)
		}
	}
	if _, ok := SecretFor(KeyModel); ok {
		t.Error("model should not be a secret")
	}
}

// Given a fully populated Settings struct, When KeyValue renders every
// non-secret key, Then none render empty and an unknown key is empty.
func TestKeyValueAllKeys(t *testing.T) {
	cfg := Settings{
		Provider: "openai", Model: "m", MaxTokens: 5, Temperature: 1.5, ThinkingBudget: 7,
		AnthropicBaseURL: "a", OpenAIBaseURL: "o",
		ClaudeSkills: []string{"s"}, ClaudeMCP: []string{"m"}, BuiltinPlugins: []string{"b"},
		CheckpointBackend: "file", CheckpointDir: "cd",
		MemoryEngine: "none", LadyMDBPath: "lp", LadyMEmbedding: "openai",
		LadyMEmbeddingModel: "em", LadyMEmbeddingBaseURL: "eb", LadyMLLM: "none",
		LadyMAutoRetain: true, LadyMTopK: 3, LadyMSystem2: true, LadyMSystem2Interval: 61, LadyMEndpoint: "http://ladym:8080", LadyMAPIUsername: "woca-worker",
		DebugLog:     true,
		MsgPlaneMode: "pg+nats", MsgPlaneNATSURL: "nats://n:4222", MsgPlaneSubject: "runs.dispatch",
		CheckpointPGHost: "ck", CheckpointPGPort: "5433", CheckpointPGDB: "ckdb", CheckpointPGUser: "cku",
		LangfuseEnabled: true, LangfuseBaseURL: "https://lf.example", LangfusePublicKey: "pk-lf",
		SearchProviders: []string{"ddg-html"}, SearchSearXNGEndpoint: "https://searx.example",
		SearchCustomEndpoint: "https://search.example/api", SearchAllowedDomains: []string{"go.dev"},
		SearchDeniedDomains: []string{"spam.example"},
		OutputStyle:         "concise",
		ScvIdleIndex:        true, ScvIdleDelay: 20, ScvBin: "/opt/scv/bin/scv", ScvHome: "/var/scv",
		LocalSandboxEnabled: true, LocalSandboxImage: "docker.io/library/alpine:3.21",
		SubagentsOverCap: SubagentsOverCapQueue, WorkflowsMaxAgents: 12, WorkflowsQueueDepth: 64,
		ModelsMaxConcurrent: 4,
	}
	for _, k := range KeyNames() {
		if _, ok := SecretFor(k); ok {
			continue
		}
		if v := KeyValue(cfg, k); v == "" {
			t.Errorf("KeyValue(%s) empty for %+v", k, cfg)
		}
	}
	if KeyValue(cfg, "nope") != "" {
		t.Error("unknown key should be empty")
	}
}

// Given default settings and the parse helpers, When Describe,
// ParseNameList, ParseBool, and FormatNameList run, Then Describe shows
// the database/provider/memory lines with masked secrets, name lists
// round-trip with parse errors on garbage, and bools accept the
// true/false/1/0/on/off/y/n spellings.
func TestDescribeAndParseHelpers(t *testing.T) {
	cfg := Default()
	out := Describe(cfg, func(name string) bool { return name == SecretOpenAIAPIKey }, "test.db")
	for _, want := range []string{"database: test.db", "provider: anthropic", "memory-engine: ladym"} {
		if !strings.Contains(out, want) {
			t.Errorf("Describe missing %q", want)
		}
	}
	if !strings.Contains(out, "openai-api-key: (set, encrypted)") || !strings.Contains(out, "anthropic-api-key: (not set)") {
		t.Error("secret masking wrong")
	}

	list, err := ParseNameList(`["x"]`)
	if err != nil || len(list) != 1 {
		t.Fatalf("ParseNameList = %v %v", list, err)
	}
	if _, err := ParseNameList("nope"); err == nil {
		t.Error("expected parse error")
	}

	for _, c := range []struct {
		v    string
		want bool
	}{
		{"true", true}, {"1", true}, {"on", true}, {"YES", true}, {"Y", true},
		{"false", false}, {"0", false}, {"off", false}, {"No", false}, {"n", false},
	} {
		got, err := ParseBool(c.v)
		if err != nil || got != c.want {
			t.Errorf("ParseBool(%q) = %v %v", c.v, got, err)
		}
	}
	if _, err := ParseBool("maybe"); err == nil {
		t.Error("expected bool error")
	}

	if FormatNameList(nil) != "[]" || FormatNameList([]string{"a"}) != `["a"]` {
		t.Error("FormatNameList")
	}
}

// Given sandbox-archive-max-bytes values (design §10.3 m-7), When Apply
// and Normalize run, Then positive integers are accepted, zero/negative/
// non-numeric values are rejected, KeyValue echoes the value, and an
// unset setting normalizes to the 512 MiB default.
func TestSandboxArchiveMaxBytes(t *testing.T) {
	var cfg Settings
	if err := Apply(&cfg, KeySandboxArchiveMaxBytes, "536870912"); err != nil {
		t.Fatalf("Apply = %v", err)
	}
	if cfg.SandboxArchiveMaxBytes != 536870912 {
		t.Fatalf("value = %d", cfg.SandboxArchiveMaxBytes)
	}
	if err := Apply(&cfg, KeySandboxArchiveMaxBytes, "0"); err == nil {
		t.Fatal("Apply(0) = nil error, want rejection")
	}
	if err := Apply(&cfg, KeySandboxArchiveMaxBytes, "-1"); err == nil {
		t.Fatal("Apply(-1) = nil error, want rejection")
	}
	if err := Apply(&cfg, KeySandboxArchiveMaxBytes, "big"); err == nil {
		t.Fatal("Apply(big) = nil error, want rejection")
	}
	if KeyValue(cfg, KeySandboxArchiveMaxBytes) != "536870912" {
		t.Fatalf("KeyValue = %q", KeyValue(cfg, KeySandboxArchiveMaxBytes))
	}
	// Normalize fills the 512 MiB default when unset.
	norm, err := (&Settings{}).Normalize()
	if err != nil {
		t.Fatal(err)
	}
	if norm.SandboxArchiveMaxBytes != DefaultSandboxArchiveMaxBytes {
		t.Fatalf("default = %d, want %d", norm.SandboxArchiveMaxBytes, DefaultSandboxArchiveMaxBytes)
	}
}

// Given the local VM sandbox keys, When Apply and KeyValue run, Then
// the enable flag round-trips as a bool and rejects non-bools, and the
// image accepts a single OCI reference but rejects embedded whitespace.
func TestLocalSandboxKeys(t *testing.T) {
	var cfg Settings
	if err := Apply(&cfg, KeyLocalSandboxEnabled, "true"); err != nil {
		t.Fatalf("Apply = %v", err)
	}
	if !cfg.LocalSandboxEnabled {
		t.Fatal("value = false")
	}
	if err := Apply(&cfg, KeyLocalSandboxEnabled, "maybe"); err == nil {
		t.Fatal("Apply(maybe) = nil error, want rejection")
	}
	if KeyValue(cfg, KeyLocalSandboxEnabled) != "true" {
		t.Fatalf("KeyValue = %q", KeyValue(cfg, KeyLocalSandboxEnabled))
	}
	if err := Apply(&cfg, KeyLocalSandboxImage, "docker.io/library/alpine:3.21"); err != nil {
		t.Fatalf("Apply(image) = %v", err)
	}
	if cfg.LocalSandboxImage != "docker.io/library/alpine:3.21" {
		t.Fatalf("image = %q", cfg.LocalSandboxImage)
	}
	if err := Apply(&cfg, KeyLocalSandboxImage, "a b"); err == nil {
		t.Fatal("Apply(two refs) = nil error, want rejection")
	}
	if KeyValue(cfg, KeyLocalSandboxImage) != "docker.io/library/alpine:3.21" {
		t.Fatalf("KeyValue(image) = %q", KeyValue(cfg, KeyLocalSandboxImage))
	}
}

// Given the vendor-gateway-era provider names (issue WoCA#6 cleanup),
// When Apply sets KeyProvider to them, Then both are rejected — a
// gateway is a standard provider plus base-url, not a provider value.
func TestProviderKeyRejectsGatewayNames(t *testing.T) {
	for _, v := range []string{"glm", "deepseek"} {
		var cfg Settings
		if err := Apply(&cfg, KeyProvider, v); err == nil {
			t.Fatalf("Apply(provider=%q) = nil error, want rejection", v)
		}
	}
}

// Given the output-style key, When Apply parses the vocabulary plus bogus
// and case-drifted values, Then every known style and "" (the clear-to-
// default spelling) land in the struct while unknown names are rejected
// (fail-closed on writes), the key is listed in KeyNames, and KeyValue
// renders it back.
func TestApplyOutputStyle(t *testing.T) {
	for _, v := range append([]string{""}, KnownOutputStyles()...) {
		cfg := Settings{}
		if err := Apply(&cfg, KeyOutputStyle, v); err != nil {
			t.Fatalf("Apply(output-style=%q): %v", v, err)
		}
		if cfg.OutputStyle != v {
			t.Fatalf("OutputStyle = %q, want %q", cfg.OutputStyle, v)
		}
	}
	// Unknown and miscapitalized names must not silently fall back to the
	// default style's missing section (Apply trims, so only post-trim
	// garbage is a reject case).
	for _, v := range []string{"bogus", "Concise"} {
		if err := Apply(&Settings{}, KeyOutputStyle, v); err == nil {
			t.Errorf("Apply(output-style=%q) = nil error, want rejection", v)
		}
	}
	if !slices.Contains(KeyNames(), KeyOutputStyle) {
		t.Fatal("KeyNames missing output-style")
	}
	if v := KeyValue(Settings{OutputStyle: "concise"}, KeyOutputStyle); v != "concise" {
		t.Fatalf("KeyValue(output-style) = %q, want concise", v)
	}
}
