// load.go materializes the effective settings: the full Load pass over
// the settings table with defaults, list parsing and the pair-applier
// Save feeds through.
package store

import (
	"encoding/json"
	"strconv"

	"github.com/projanvil/woca/engine/settings"
)

// Load reads all settings keys; missing keys fall back to settings.Default.
func (s *Store) Load() settings.Settings {
	out := settings.Default()
	if s == nil || s.db == nil {
		return out
	}
	rows, err := s.db.Query(`SELECT key, value FROM settings`)
	if err != nil {
		return out
	}
	defer func() { _ = rows.Close() }()
	pairs := map[string]string{}
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err == nil {
			pairs[k] = v
		}
	}
	applyPairs(&out, pairs)
	if n, err := out.Normalize(); err == nil {
		out = n
	}
	s.managed.applyOverlay(&out)
	return out
}

func applyPairs(out *settings.Settings, pairs map[string]string) {
	if v, ok := pairs["provider"]; ok {
		out.Provider = v
	}
	if v, ok := pairs["model"]; ok {
		out.Model = v
	}
	if v, ok := pairs["max_tokens"]; ok {
		if n, err := strconv.Atoi(v); err == nil {
			out.MaxTokens = n
		}
	}
	if v, ok := pairs["temperature"]; ok {
		if f, err := strconv.ParseFloat(v, 64); err == nil {
			out.Temperature = f
		}
	}
	if v, ok := pairs["thinking_budget"]; ok {
		if n, err := strconv.Atoi(v); err == nil {
			out.ThinkingBudget = n
		}
	}
	if v, ok := pairs["anthropic_base_url"]; ok {
		out.AnthropicBaseURL = v
	}
	if v, ok := pairs["openai_base_url"]; ok {
		out.OpenAIBaseURL = v
	}
	if v, ok := pairs["claude_skills"]; ok {
		out.ClaudeSkills = parseNameList(v)
	}
	if v, ok := pairs["claude_mcp"]; ok {
		out.ClaudeMCP = parseNameList(v)
	}
	if v, ok := pairs["builtin_plugins"]; ok {
		out.BuiltinPlugins = parseNameList(v)
	}
	if v, ok := pairs["builtin_skills"]; ok {
		out.BuiltinSkills = parseNameList(v)
	}
	if v, ok := pairs["disabled_plugins"]; ok {
		out.DisabledPlugins = parseNameList(v)
	}
	if v, ok := pairs["checkpoint_backend"]; ok {
		out.CheckpointBackend = v
	}
	if v, ok := pairs["checkpoint_dir"]; ok {
		out.CheckpointDir = v
	}
	if v, ok := pairs["output_style"]; ok {
		out.OutputStyle = v
	}
	if v, ok := pairs["debug_log"]; ok {
		out.DebugLog, _ = settings.ParseBool(v)
	}
	if v, ok := pairs["msg_plane_mode"]; ok {
		out.MsgPlaneMode = v
	}
	if v, ok := pairs["msg_plane_nats_url"]; ok {
		out.MsgPlaneNATSURL = v
	}
	if v, ok := pairs["msg_plane_subject"]; ok {
		out.MsgPlaneSubject = v
	}
	if v, ok := pairs["model_whitelist"]; ok {
		out.ModelWhitelist = v
	}
	if v, ok := pairs["langfuse_enabled"]; ok {
		if b, err := settings.ParseBool(v); err == nil {
			out.LangfuseEnabled = b
		}
	}
	if v, ok := pairs["langfuse_base_url"]; ok {
		out.LangfuseBaseURL = v
	}
	if v, ok := pairs["langfuse_public_key"]; ok {
		out.LangfusePublicKey = v
	}
	if v, ok := pairs["relay_url"]; ok {
		out.RelayURL = v
	}
	if v, ok := pairs["checkpoint_pg_host"]; ok {
		out.CheckpointPGHost = v
	}
	if v, ok := pairs["checkpoint_pg_port"]; ok {
		out.CheckpointPGPort = v
	}
	if v, ok := pairs["checkpoint_pg_db"]; ok {
		out.CheckpointPGDB = v
	}
	if v, ok := pairs["checkpoint_pg_user"]; ok {
		out.CheckpointPGUser = v
	}
	if v, ok := pairs["memory_engine"]; ok {
		out.MemoryEngine = v
	}
	if v, ok := pairs["ladym_db_path"]; ok {
		out.LadyMDBPath = v
	}
	if v, ok := pairs["ladym_embedding"]; ok {
		out.LadyMEmbedding = v
	}
	if v, ok := pairs["ladym_embedding_model"]; ok {
		out.LadyMEmbeddingModel = v
	}
	if v, ok := pairs["ladym_embedding_base_url"]; ok {
		out.LadyMEmbeddingBaseURL = v
	}
	if v, ok := pairs["ladym_llm"]; ok {
		out.LadyMLLM = v
	}
	if v, ok := pairs["ladym_autoretain"]; ok {
		out.LadyMAutoRetain, _ = settings.ParseBool(v)
	}
	if v, ok := pairs["ladym_topk"]; ok {
		if n, err := strconv.Atoi(v); err == nil {
			out.LadyMTopK = n
		}
	}
	if v, ok := pairs["ladym_system2"]; ok {
		out.LadyMSystem2, _ = settings.ParseBool(v)
	}
	if v, ok := pairs["ladym_system2_interval"]; ok {
		if n, err := strconv.Atoi(v); err == nil {
			out.LadyMSystem2Interval = n
		}
	}
	if v, ok := pairs["ladym_endpoint"]; ok {
		out.LadyMEndpoint = v
	}
	if v, ok := pairs["ladym_api_username"]; ok {
		out.LadyMAPIUsername = v
	}
	if v, ok := pairs["search_providers"]; ok {
		out.SearchProviders = parseNameList(v)
	}
	if v, ok := pairs["search_searxng_endpoint"]; ok {
		out.SearchSearXNGEndpoint = v
	}
	if v, ok := pairs["search_custom_endpoint"]; ok {
		out.SearchCustomEndpoint = v
	}
	if v, ok := pairs["search_allowed_domains"]; ok {
		out.SearchAllowedDomains = parseNameList(v)
	}
	if v, ok := pairs["search_denied_domains"]; ok {
		out.SearchDeniedDomains = parseNameList(v)
	}
	if v, ok := pairs["auto_wake"]; ok {
		out.AutoWake, _ = settings.ParseBool(v)
	}
	if v, ok := pairs["auto_wake_limit"]; ok {
		if n, err := strconv.Atoi(v); err == nil {
			out.AutoWakeLimit = n
		}
	}
	if v, ok := pairs["subagents_max_concurrent"]; ok {
		if n, err := strconv.Atoi(v); err == nil {
			out.SubagentsMaxConcurrent = n
		}
	}
	if v, ok := pairs["scv_idle_index"]; ok {
		out.ScvIdleIndex, _ = settings.ParseBool(v)
	}
	if v, ok := pairs["scv_idle_delay"]; ok {
		if n, err := strconv.Atoi(v); err == nil {
			out.ScvIdleDelay = n
		}
	}
	if v, ok := pairs["scv_bin"]; ok {
		out.ScvBin = v
	}
	if v, ok := pairs["scv_home"]; ok {
		out.ScvHome = v
	}
	if v, ok := pairs["local_sandbox_enabled"]; ok {
		out.LocalSandboxEnabled, _ = settings.ParseBool(v)
	}
	if v, ok := pairs["local_sandbox_image"]; ok {
		out.LocalSandboxImage = v
	}
	if v, ok := pairs["apps_enabled"]; ok {
		out.AppsEnabled, _ = settings.ParseBool(v)
	}
	if v, ok := pairs["workflows_enabled"]; ok {
		if b, err := strconv.ParseBool(v); err == nil {
			out.WorkflowsEnabled = b
		}
	}
	if v, ok := pairs["workflows_max_agents"]; ok {
		if n, err := strconv.Atoi(v); err == nil {
			out.WorkflowsMaxAgents = n
		}
	}
	if v, ok := pairs["workflows_queue_depth"]; ok {
		if n, err := strconv.Atoi(v); err == nil {
			out.WorkflowsQueueDepth = n
		}
	}
	if v, ok := pairs["models_max_concurrent"]; ok {
		if n, err := strconv.Atoi(v); err == nil {
			out.ModelsMaxConcurrent = n
		}
	}
	if v, ok := pairs["subagents_over_cap"]; ok {
		out.SubagentsOverCap = v
	}
	if v, ok := pairs["apps_max_bytes"]; ok {
		if n, err := strconv.Atoi(v); err == nil {
			out.AppsMaxBytes = n
		}
	}
}

func orDefaultStr(v, def string) string {
	if v == "" {
		return def
	}
	return v
}

func parseNameList(v string) []string {
	if v == "" {
		return nil
	}
	var out []string
	if err := json.Unmarshal([]byte(v), &out); err != nil {
		return nil
	}
	return out
}
