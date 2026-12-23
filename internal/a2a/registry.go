package a2a

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"

	enginea2a "github.com/projanvil/woca/engine/a2a"
)

// skillsFile is the explicit per-workspace capability declaration
// (<workspace>/.woca/a2a.json — JSON to stay stdlib-only). Skills are
// declared, never auto-enumerated: exporting a workspace's tool inventory
// would leak its internal face (opaque execution, design spec §3.D2-1).
type skillsFile struct {
	Skills []enginea2a.Skill `json:"skills"`
}

// Registry derives discovery cards from the host's workspace list, reading
// each workspace's .woca/a2a.json when present. A workspace without a
// declaration still gets a card with one implicit skill — every side agent
// is delegatable by default; the file refines what it advertises.
type Registry struct {
	host Host

	mu    sync.Mutex
	cache map[string]skillsFile // workspace path -> parsed declaration
}

// NewRegistry builds the registry over a host.
func NewRegistry(host Host) *Registry {
	return &Registry{host: host, cache: map[string]skillsFile{}}
}

// Card derives the discovery card for one workspace.
func (r *Registry) Card(ws string) enginea2a.AgentCard {
	name := r.host.WorkspaceName(ws)
	if name == "" {
		name = filepath.Base(ws)
	}
	return enginea2a.AgentCard{
		Name:        name,
		Description: "Side agent for workspace " + name,
		Skills:      r.skills(ws),
	}
}

// List returns every known workspace's card.
func (r *Registry) List() []enginea2a.AgentCard {
	out := make([]enginea2a.AgentCard, 0)
	for _, ws := range r.host.Workspaces() {
		out = append(out, r.Card(ws))
	}
	return out
}

// Match finds workspaces whose card matches a query: name prefix or any
// skill tag/name/description substring (case-insensitive). An empty query
// matches everything.
func (r *Registry) Match(query string) []enginea2a.AgentCard {
	q := strings.ToLower(strings.TrimSpace(query))
	cards := r.List()
	if q == "" {
		return cards
	}
	var out []enginea2a.AgentCard
	for _, c := range cards {
		if cardMatches(c, q) {
			out = append(out, c)
		}
	}
	return out
}

func cardMatches(c enginea2a.AgentCard, q string) bool {
	if strings.Contains(strings.ToLower(c.Name), q) {
		return true
	}
	for _, s := range c.Skills {
		if strings.Contains(strings.ToLower(s.Name), q) ||
			strings.Contains(strings.ToLower(s.ID), q) ||
			strings.Contains(strings.ToLower(s.Description), q) {
			return true
		}
		for _, t := range s.Tags {
			if strings.Contains(strings.ToLower(t), q) {
				return true
			}
		}
	}
	return false
}

// skills reads the workspace declaration with a simple presence cache: a
// file read once per process life. Editing the declaration takes effect for
// new cards after a server restart — acceptable for a declaration surface.
func (r *Registry) skills(ws string) []enginea2a.Skill {
	r.mu.Lock()
	defer r.mu.Unlock()
	if decl, ok := r.cache[ws]; ok {
		return withDefaultSkills(decl.Skills, r.host.WorkspaceName(ws))
	}
	var decl skillsFile
	if b, err := os.ReadFile(filepath.Join(ws, ".woca", "a2a.json")); err == nil {
		_ = json.Unmarshal(b, &decl) // malformed declaration degrades to defaults
	}
	r.cache[ws] = decl
	return withDefaultSkills(decl.Skills, r.host.WorkspaceName(ws))
}

// withDefaultSkills guarantees one delegatable skill so the implicit
// contract holds (every side agent accepts work).
func withDefaultSkills(declared []enginea2a.Skill, wsName string) []enginea2a.Skill {
	if len(declared) > 0 {
		return declared
	}
	if wsName == "" {
		wsName = "workspace"
	}
	return []enginea2a.Skill{{
		ID:          "workspace",
		Name:        wsName,
		Description: "Delegate work to this workspace's side agent.",
	}}
}
