// tools.go builds the SCV host-tool declarations for engine injection:
// read-only graph queries over the Store (scv_repos/search/node/cypher/
// impact, CatRead) plus remote run-control scv_run/scv_job when a Client
// is set.

package scv

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	coretools "github.com/projanvil/langchain-golang/core/tools"

	"github.com/projanvil/woca/engine"
	"github.com/projanvil/woca/engine/tools"
)

// Tools builds the SCV host-tool declarations for engine injection:
// read-only graph queries over the local snapshots, plus run-control
// tools against the remote service when client is non-nil.
//
//	decls := scv.Tools(store, client)
//	eng, _ := engine.New(ctx, ...,
//		engine.WithTools(append(engine.UseBuiltin(), decls...)...),
//	)
//
// The graph tools are CatRead (the same category SCV's own ReadVG tool
// declares); scv_run is CatWrite — an analysis writes artifacts on the
// SCV host. A nil store or client skips its half; both nil is an error.
func Tools(store *Store, client *Client) ([]engine.ToolDecl, error) {
	if store == nil && client == nil {
		return nil, fmt.Errorf("scv: Tools needs a store, a client, or both")
	}
	var out []engine.ToolDecl
	if store != nil {
		out = append(out,
			engine.HostTool(tools.MustTool(scvReposTool(store)), tools.CatRead),
			engine.HostTool(tools.MustTool(scvSearchTool(store)), tools.CatRead),
			engine.HostTool(tools.MustTool(scyNodeTool(store)), tools.CatRead),
			engine.HostTool(tools.MustTool(scvCypherTool(store)), tools.CatRead),
			engine.HostTool(tools.MustTool(scvImpactTool(store)), tools.CatRead),
		)
	}
	if client != nil {
		out = append(out,
			engine.HostTool(tools.MustTool(scvRunTool(client)), tools.CatWrite),
			engine.HostTool(tools.MustTool(scvJobTool(client)), tools.CatRead),
		)
	}
	return out, nil
}

func scvReposTool(s *Store) (coretools.Func, error) {
	return coretools.FromFunc("scv_repos",
		"List repositories with analyzed code graphs (structure snapshots), their node and edge counts.",
		func(ctx context.Context) (coretools.Result, error) {
			repos, err := s.Repos()
			if err != nil {
				return coretools.Result{}, err
			}
			if len(repos) == 0 {
				return coretools.Result{Content: "(no analyzed repositories)"}, nil
			}
			lines := make([]string, 0, len(repos))
			for _, r := range repos {
				lines = append(lines, fmt.Sprintf("%s: %d nodes, %d edges", r.Repo, r.Nodes, r.Edges))
			}
			return coretools.Result{Content: strings.Join(lines, "\n")}, nil
		})
}

func scvSearchTool(s *Store) (coretools.Func, error) {
	type args struct {
		Repo  string `json:"repo"`
		Query string `json:"query"`
		Limit int    `json:"limit,omitempty"`
	}
	return coretools.FromFunc("scv_search",
		"Search analyzed code symbols by name substring (case-insensitive). Returns symbol nodes with their key, kind and file path.",
		func(ctx context.Context, in args) (coretools.Result, error) {
			hits, err := s.Search(in.Repo, in.Query, in.Limit)
			if err != nil {
				return coretools.Result{}, err
			}
			if len(hits) == 0 {
				return coretools.Result{Content: "(no hits)"}, nil
			}
			lines := make([]string, 0, len(hits))
			for _, h := range hits {
				path, _ := h.Props["path"].(string)
				lines = append(lines, fmt.Sprintf("%s [%s] %s", h.Key, h.Label, path))
			}
			return coretools.Result{Content: strings.Join(lines, "\n")}, nil
		})
}

func scyNodeTool(s *Store) (coretools.Func, error) {
	type args struct {
		Repo string `json:"repo"`
		Key  string `json:"key"`
	}
	return coretools.FromFunc("scv_node",
		"Read one graph node's full record: key, label and every extracted property (path, ranges, stereotypes).",
		func(ctx context.Context, in args) (coretools.Result, error) {
			n, err := s.Node(in.Repo, in.Key)
			if err != nil {
				return coretools.Result{}, err
			}
			data, err := json.MarshalIndent(n, "", "  ")
			if err != nil {
				return coretools.Result{}, err
			}
			return coretools.Result{Content: string(data)}, nil
		})
}

func scvCypherTool(s *Store) (coretools.Func, error) {
	type args struct {
		Repo  string `json:"repo"`
		Query string `json:"query"`
		Limit int    `json:"limit,omitempty"`
	}
	return coretools.FromFunc("scv_cypher",
		"Run a Cypher-subset query against one repository's code graph (MATCH/WHERE/RETURN, WITH, UNWIND, OPTIONAL MATCH; "+
			"CONTAINS over name/path uses the full-text index). Edges: CONTAINS, CALLS, IMPORTS, IMPLEMENTS, EXTENDS, REFERENCES, INJECTS.",
		func(ctx context.Context, in args) (coretools.Result, error) {
			res, err := s.Cypher(in.Repo, in.Query, in.Limit)
			if err != nil {
				return coretools.Result{}, err
			}
			data, err := json.MarshalIndent(res, "", "  ")
			if err != nil {
				return coretools.Result{}, err
			}
			return coretools.Result{Content: string(data)}, nil
		})
}

func scvImpactTool(s *Store) (coretools.Func, error) {
	type args struct {
		Repo      string   `json:"repo"`
		Key       string   `json:"key"`
		Direction string   `json:"direction,omitempty"` // out | in | both
		Labels    []string `json:"labels,omitempty"`
		Limit     int      `json:"limit,omitempty"`
	}
	return coretools.FromFunc("scv_impact",
		"Blast-radius analysis from one node: everything transitively affected. direction=out (default) answers \"what does changing this affect\"; in answers \"what does it depend on\".",
		func(ctx context.Context, in args) (coretools.Result, error) {
			res, err := s.Impact(in.Repo, in.Key, in.Direction, in.Labels, in.Limit)
			if err != nil {
				return coretools.Result{}, err
			}
			data, err := json.MarshalIndent(res, "", "  ")
			if err != nil {
				return coretools.Result{}, err
			}
			return coretools.Result{Content: string(data)}, nil
		})
}

func scvRunTool(c *Client) (coretools.Func, error) {
	type args struct {
		Source  string `json:"source"`
		Project string `json:"project,omitempty"`
		Lang    string `json:"lang,omitempty"`
		Force   bool   `json:"force,omitempty"`
	}
	return coretools.FromFunc("scv_run",
		"Start an SCV analysis of a source root (git URL, worktree, or local directory) on the SCV service. "+
			"Returns a job id; poll it with scv_job. The code graph becomes queryable when the run reaches done.",
		func(ctx context.Context, in args) (coretools.Result, error) {
			start, err := c.Run(ctx, RunRequest{
				Source: in.Source, Project: in.Project, Lang: in.Lang, Force: in.Force,
			})
			if err != nil {
				return coretools.Result{}, err
			}
			return coretools.Result{Content: fmt.Sprintf("job %s started (resumed_from %q)", start.JobID, start.ResumedFrom)}, nil
		})
}

func scvJobTool(c *Client) (coretools.Func, error) {
	type args struct {
		JobID string `json:"job_id"`
		Wait  bool   `json:"wait,omitempty"`
	}
	return coretools.FromFunc("scv_job",
		"Read one SCV job's state and stage progress. wait=true blocks until the job is done/failed/cancelled/skipped.",
		func(ctx context.Context, in args) (coretools.Result, error) {
			if in.Wait {
				st, err := c.Wait(ctx, in.JobID)
				if err != nil && st == nil {
					return coretools.Result{}, err
				}
				data, _ := json.MarshalIndent(st, "", "  ")
				return coretools.Result{Content: string(data)}, nil
			}
			p, err := c.Progress(ctx, in.JobID)
			if err != nil {
				return coretools.Result{}, err
			}
			data, err := json.MarshalIndent(p, "", "  ")
			if err != nil {
				return coretools.Result{}, err
			}
			return coretools.Result{Content: string(data)}, nil
		})
}
