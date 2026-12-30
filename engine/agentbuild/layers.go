// agentbuild/layers.go loads config layers — hooks, permission rules,
// skills, agent definitions, MCP specs — from workspace, home, and
// plugin sources and merges them with conflict logging.

package agentbuild

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/rs/zerolog"

	coretools "github.com/projanvil/langchain-golang/core/tools"

	"github.com/projanvil/woca/engine/agents"
	"github.com/projanvil/woca/engine/claudeenv"
	"github.com/projanvil/woca/engine/hooks"
	"github.com/projanvil/woca/engine/mcp"
	"github.com/projanvil/woca/engine/merge"
	"github.com/projanvil/woca/engine/permissions"
	"github.com/projanvil/woca/engine/platform/executor"
	"github.com/projanvil/woca/engine/plugins"
	"github.com/projanvil/woca/engine/pluginsfs"
	"github.com/projanvil/woca/engine/settings"
	"github.com/projanvil/woca/engine/skills"
)

// loadHooksConfig merges the user (~/.woca/settings.json) and project
// (.woca/settings.json) hook configs, then appends the plugins' hook
// entries: hooks run together (append semantics, no dedupe), with project
// entries first and plugin entries after.
func LoadHooksConfig(workdir string, pluginList []plugins.Plugin) hooks.Config {
	home, _ := os.UserHomeDir()
	return loadHooksConfigFrom(home, workdir, pluginList)
}

// loadHooksConfigFrom is LoadHooksConfig with an explicit host home (""
// skips the user-level file — the NoHostImports posture).
func loadHooksConfigFrom(home, workdir string, pluginList []plugins.Plugin) hooks.Config {
	paths := []string{}
	if home != "" {
		paths = append(paths, filepath.Join(home, ".woca", "settings.json"))
	}
	paths = append(paths, filepath.Join(workdir, ".woca", "settings.json"))

	var merged hooks.Config
	for _, p := range paths {
		cfg, err := hooks.Load(p)
		if err != nil {
			continue
		}
		// Same append merge as the plugin pass below; source "" leaves the
		// settings entries' (always empty) Source untouched.
		appendHookEvents(&merged, cfg, "")
	}
	for _, pl := range pluginList {
		appendHookEvents(&merged, pl.Hooks, "plugin/"+pl.Manifest.Name)
	}
	return merged
}

// appendHookEvents appends src's event entries to dst, tagging every entry
// with source ("plugin/<name>", display-only). Entries are copied so the
// shared plugin list is never mutated.
func appendHookEvents(dst *hooks.Config, src hooks.Config, source string) {
	tag := func(entries []hooks.Entry) []hooks.Entry {
		if len(entries) == 0 {
			return nil
		}
		out := make([]hooks.Entry, len(entries))
		for i, e := range entries {
			e.Source = source
			out[i] = e
		}
		return out
	}
	dstEvents := map[string]*[]hooks.Entry{}
	dst.EachEvent(func(name string, entries *[]hooks.Entry) { dstEvents[name] = entries })
	src.EachEvent(func(name string, entries *[]hooks.Entry) {
		*dstEvents[name] = append(*dstEvents[name], tag(*entries)...)
	})
}

// loadPermissions loads permission rules from settings.json files (user and
// project), merging them.
func LoadPermissions(workdir string) *permissions.Rules {
	home, _ := os.UserHomeDir()
	return loadPermissionsFrom(home, workdir)
}

// loadPermissionsFrom is LoadPermissions with an explicit host home (""
// skips the user-level file).
func loadPermissionsFrom(home, workdir string) *permissions.Rules {
	paths := []string{}
	if home != "" {
		paths = append(paths, filepath.Join(home, ".woca", "settings.json"))
	}
	paths = append(paths, filepath.Join(workdir, ".woca", "settings.json"))

	var merged permissions.Rules
	for _, p := range paths {
		r, err := permissions.Load(p)
		if err != nil {
			continue
		}
		merged.Allow = append(merged.Allow, r.Allow...)
		merged.Deny = append(merged.Deny, r.Deny...)
		merged.Ask = append(merged.Ask, r.Ask...)
	}
	return &merged
}

// loadSkills loads skills from layered directories: workspace roots (workDir
// up to the git root, .woca/skills before .claude/skills in each directory)
// win over the user root ~/.woca/skills. Same-name skills resolve to the
// higher layer — workspace beats user, which reverses the old first-hit
// semantics where the user root (loaded first) silently won.
// managedRoot is the operator-delivered layer's home: the config plane
// materializes delivered skills and MCP specs here (product design: the
// admin authors in the config console, bridges pull; user-level config
// still wins — the managed layer only fills gaps).
func managedRoot() string {
	if h := os.Getenv("WOCA_HOME"); h != "" {
		return filepath.Join(h, "managed")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return managedRootFrom(home)
}

// managedRootFrom derives the managed layer under the given home (""
// stays "" - the NoHostImports posture).
func managedRootFrom(home string) string {
	if home == "" {
		return ""
	}
	return filepath.Join(home, ".woca", "managed")
}

// builtinSkills loads the embedded method-skill set (woca-plugins/skills,
// vendored from open-source collections such as obra/superpowers). allow,
// when non-empty, keeps only the named skills (the builtin-skills settings
// key); empty means the whole set. excluded drops named skills regardless of
// the allowlist — the capability gates use it (an authoring skill must not
// advertise a tool the toolset does not carry). Builtin skills enter the
// merge at the lowest level, so operator-delivered, user and workspace
// skills of the same name shadow them.
func builtinSkills(allow, excluded []string) []skills.Skill {
	list, err := skills.LoadFS(pluginsfs.SkillsFS())
	if err != nil || len(list) == 0 {
		return nil
	}
	if len(excluded) > 0 {
		drop := make(map[string]bool, len(excluded))
		for _, n := range excluded {
			drop[n] = true
		}
		filtered := make([]skills.Skill, 0, len(list))
		for _, s := range list {
			if !drop[s.Name] {
				filtered = append(filtered, s)
			}
		}
		list = filtered
	}
	if len(allow) > 0 {
		keep := make(map[string]bool, len(allow))
		for _, n := range allow {
			keep[n] = true
		}
		filtered := make([]skills.Skill, 0, len(list))
		for _, s := range list {
			if keep[s.Name] {
				filtered = append(filtered, s)
			}
		}
		list = filtered
	}
	return list
}

func LoadSkills(workdir string, builtinAllow []string, pluginList []plugins.Plugin, log zerolog.Logger, excluded ...string) []skills.Skill {
	home, _ := os.UserHomeDir()
	return LoadSkillsFrom(home, workdir, builtinAllow, pluginList, log, excluded...)
}

// LoadSkillsFrom is LoadSkills with an explicit host home ("" drops the
// user and managed layers - the NoHostImports posture).
func LoadSkillsFrom(home, workdir string, builtinAllow []string, pluginList []plugins.Plugin, log zerolog.Logger, excluded ...string) []skills.Skill {
	var es []merge.Entry[skills.Skill]
	// Builtin layer (lowest): method skills shipped in the binary.
	for _, s := range builtinSkills(builtinAllow, excluded) {
		es = append(es, merge.Entry[skills.Skill]{
			Name: s.Name, Value: s, Level: merge.LevelBuiltin, Order: 0, Source: s.Source,
		})
	}
	// Managed layer: operator-delivered skills from the config plane,
	// materialized by the managed-config apply.
	if root := managedRootFrom(home); root != "" {
		if list, err := skills.Load(filepath.Join(root, "skills")); err == nil {
			for _, s := range list {
				es = append(es, merge.Entry[skills.Skill]{
					Name: s.Name, Value: s, Level: merge.LevelManaged, Order: 0, Source: s.Source,
				})
			}
		}
	}
	// Plugin layer: plugin skills (already namespaced "<plugin>-<skill>"
	// by the loader) sit between managed and user — user and workspace
	// skills shadow them, they shadow managed and builtin ones.
	for i, pl := range pluginList {
		for _, s := range pl.Skills {
			es = append(es, merge.Entry[skills.Skill]{
				Name: s.Name, Value: s, Level: merge.LevelPlugin,
				Order: i, Source: "plugin/" + pl.Manifest.Name,
			})
		}
	}
	for i, dir := range merge.WorkspaceDirs(workdir) {
		for j, sub := range []string{".woca", ".claude"} {
			root := filepath.Join(dir, sub, "skills")
			list, err := skills.Load(root)
			if err != nil || len(list) == 0 {
				continue
			}
			for _, s := range list {
				es = append(es, merge.Entry[skills.Skill]{
					Name: s.Name, Value: s, Level: merge.LevelWorkspace,
					Order: i*2 + j, Source: s.Source,
				})
			}
		}
	}
	if home != "" {
		if list, err := skills.Load(filepath.Join(home, ".woca", "skills")); err == nil {
			for _, s := range list {
				es = append(es, merge.Entry[skills.Skill]{
					Name: s.Name, Value: s, Level: merge.LevelUser,
					Order: 0, Source: s.Source,
				})
			}
		}
	}
	merged, conflicts := merge.Entries(es)
	logMergeConflicts(log, "skill", conflicts)
	out := make([]skills.Skill, 0, len(merged))
	for _, e := range merged {
		out = append(out, e.Value)
	}
	// Plugin commands append after the merge: their "<plugin>:<command>"
	// names cannot collide with any layer's skill names.
	for _, pl := range pluginList {
		out = append(out, pl.Commands...)
	}
	return out
}

// logMergeConflicts emits one structured log line per layered-merge
// conflict (D6: observability without a UI panel).
func logMergeConflicts(log zerolog.Logger, kind string, conflicts []merge.Conflict) {
	for _, c := range conflicts {
		log.Info().Str("kind", kind).Str("name", c.Name).
			Str("winner", c.Winner).Str("loser", c.Loser).
			Msg("config merge conflict resolved")
	}
}

// skillManifest renders the skill list injected into the system prompt (the
// Skill tool's static description no longer carries it — the list is
// workspace-scoped).
func SkillManifest(list []skills.Skill) string {
	var b strings.Builder
	for _, s := range list {
		fmt.Fprintf(&b, "- %s: %s\n", s.Name, s.Description)
	}
	return b.String()
}

// loadAgents loads custom subagent definitions from layered directories:
// workDir/.woca/agents plus every ancestor's up to the git root, winning
// over the user root ~/.woca/agents on name conflicts.
func LoadAgents(workdir string, log zerolog.Logger) []agents.Definition {
	home, _ := os.UserHomeDir()
	return LoadAgentsFrom(home, workdir, log)
}

// LoadAgentsFrom is LoadAgents with an explicit host home ("" drops the
// user layer).
func LoadAgentsFrom(home, workdir string, log zerolog.Logger) []agents.Definition {
	var es []merge.Entry[agents.Definition]
	for i, dir := range merge.WorkspaceDirs(workdir) {
		list, err := agents.Load(filepath.Join(dir, ".woca", "agents"))
		if err != nil || len(list) == 0 {
			continue
		}
		for _, d := range list {
			es = append(es, merge.Entry[agents.Definition]{
				Name: d.Name, Value: d, Level: merge.LevelWorkspace,
				Order: i, Source: d.Source,
			})
		}
	}
	if home != "" {
		if list, err := agents.Load(filepath.Join(home, ".woca", "agents")); err == nil {
			for _, d := range list {
				es = append(es, merge.Entry[agents.Definition]{
					Name: d.Name, Value: d, Level: merge.LevelUser,
					Order: 0, Source: d.Source,
				})
			}
		}
	}
	merged, conflicts := merge.Entries(es)
	logMergeConflicts(log, "agent", conflicts)
	out := make([]agents.Definition, 0, len(merged))
	for _, e := range merged {
		out = append(out, e.Value)
	}
	return out
}

// mergeMCPSpecs deduplicates name=command MCP specs across the three layers:
// --mcp flags beat workDir/.woca/mcp.json beat ~/.woca/mcp.json (D5/D6).
// Same-layer duplicates keep the first occurrence; invalid specs are warned
// and dropped. Connecting the merged list fixes the same-name
// double-connect bug.
// loadManagedMCPSpecs reads the operator-delivered MCP specs (the config
// plane materializes them as mcp.json inside the managed root).
func loadManagedMCPSpecs() []string {
	return loadManagedMCPSpecsFrom(managedRoot())
}

func loadManagedMCPSpecsFrom(home string) []string {
	root := managedRootFrom(home)
	if root == "" {
		return nil
	}
	specs, err := claudeenv.LoadMCPConfig(root)
	if err != nil {
		return nil
	}
	return specs
}

func MergeMCPSpecs(flag, workspace, user, plugin []string, log zerolog.Logger) []string {
	return MergeMCPSpecsLayered(flag, workspace, user, plugin, loadManagedMCPSpecs(), log)
}

// MergeMCPSpecsFrom is MergeMCPSpecs with an explicit host home: the
// managed layer derives from it ("" drops the managed layer).
func MergeMCPSpecsFrom(home string, flag, workspace, user, plugin []string, log zerolog.Logger) []string {
	return MergeMCPSpecsLayered(flag, workspace, user, plugin, loadManagedMCPSpecsFrom(home), log)
}

// MergeMCPSpecsLayered is mergeMCPSpecs with explicit plugin and managed
// layers: flag > workspace > user > plugin > managed. The user's own config
// beats plugins; plugins beat operator-managed defaults.
func MergeMCPSpecsLayered(flag, workspace, user, plugin, managed []string, log zerolog.Logger) []string {
	layer := func(specs []string, lvl merge.Level) []merge.Entry[string] {
		var es []merge.Entry[string]
		for i, spec := range specs {
			name, _, ok := strings.Cut(spec, "=")
			if !ok || strings.TrimSpace(name) == "" {
				log.Warn().Str("spec", spec).Str("layer", lvl.String()).Msg("invalid mcp spec, expected name=command")
				continue
			}
			es = append(es, merge.Entry[string]{
				Name: name, Value: spec, Level: lvl, Order: i,
				Source: lvl.String(),
			})
		}
		return es
	}
	es := append(append(append(append(layer(flag, merge.LevelFlag), layer(workspace, merge.LevelWorkspace)...), layer(user, merge.LevelUser)...), layer(plugin, merge.LevelPlugin)...), layer(managed, merge.LevelManaged)...)
	merged, conflicts := merge.Entries(es)
	logMergeConflicts(log, "mcp", conflicts)
	out := make([]string, 0, len(merged))
	for _, e := range merged {
		out = append(out, e.Value)
	}
	return out
}

// mcpTokenFor reads a server's stored OAuth token (encrypted in the
// secrets table by `woca mcp auth` / the McpAuth tool); nil when absent.
func mcpTokenFor(st settings.Source, name string) func() string {
	if st == nil {
		return nil
	}
	secret := mcp.McpTokenSecretPrefix + name + "_token"
	if !st.HasSecret(secret) {
		return nil
	}
	return func() string { return st.GetSecret(secret) }
}

// connectMCP starts MCP servers and returns their tools plus the clients
// (kept for between-turn tool refreshes). Server processes spawn through x.
func ConnectMCP(ctx context.Context, log zerolog.Logger, servers []string, st settings.Source, x executor.Executor) ([]coretools.Tool, []*mcp.Client) {
	var out []coretools.Tool
	var clients []*mcp.Client
	for _, spec := range servers {
		name, command, ok := strings.Cut(spec, "=")
		if !ok || strings.TrimSpace(command) == "" {
			log.Warn().Str("spec", spec).Msg("invalid --mcp value, expected name=command or name=http(s)://endpoint")
			continue
		}
		var client *mcp.Client
		token := mcpTokenFor(st, name)
		if rest, ok := strings.CutPrefix(command, "sse+"); ok &&
			(strings.HasPrefix(rest, "http://") || strings.HasPrefix(rest, "https://")) {
			// The legacy-transport marker: name=sse+url routes the URL to
			// the SSE client instead of streamable HTTP.
			client = mcp.NewSSEAuth(name, rest, token)
		} else if strings.HasPrefix(command, "http://") || strings.HasPrefix(command, "https://") {
			client = mcp.NewStreamableHTTPAuth(name, command, token)
		} else {
			client = mcp.NewStdioWithExecutor(x, name, "sh", "-c", command)
		}
		if client == nil {
			log.Warn().Str("name", name).Msg("failed to start MCP server")
			continue
		}
		if err := client.Initialize(ctx); err != nil {
			log.Warn().Str("name", name).Err(err).Msg("MCP initialize failed")
			continue
		}
		list, err := client.ListTools(ctx)
		if err != nil {
			log.Warn().Str("name", name).Err(err).Msg("MCP tools/list failed")
			continue
		}
		clients = append(clients, client)
		out = append(out, client.AsTools(name, list)...)
		out = append(out, client.AsResourceTools(name)...)
		out = append(out, client.AsPromptTools(name)...)
		log.Info().Str("name", name).Int("tools", len(list)).Msg("connected MCP server")
	}
	return out, clients
}

// refreshMCPTools re-lists tools from connected MCP servers, for the
// between-turn tool refresh (hot-added tools become usable next round).
func RefreshMCPTools(ctx context.Context, log zerolog.Logger, clients []*mcp.Client) []coretools.Tool {
	var out []coretools.Tool
	for _, client := range clients {
		list, err := client.ListTools(ctx)
		if err != nil {
			continue
		}
		name := client.Name()
		out = append(out, client.AsTools(name, list)...)
		out = append(out, client.AsResourceTools(name)...)
		out = append(out, client.AsPromptTools(name)...)
	}
	return out
}
