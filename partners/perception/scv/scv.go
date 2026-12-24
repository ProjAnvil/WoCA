// Package scv is the official SCV partner for the woca engine: the two
// halves of SCV (Source Code Vault) behind one import —
//
//   - the remote client (Remote), the HTTP service a `scv serve`
//     deployment exposes: start and follow code-analysis runs over
//     /api/v1;
//   - the graph store (Graphs), a read-only query surface over the
//     structure.vg snapshots those runs leave under the SCV home
//     (repos, symbol search, node lookup, Cypher, blast-radius impact).
//
// LadyM v0.11.0 stopped parsing code; SCV owns code structure. This
// package is where that capability lives for embedded hosts: analysis
// runs through the remote client, queries through the local snapshots —
// the same files SCV's own CLI and graph MCP read, so no second source
// of truth exists.
//
// Importing this package links github.com/projanvil/vectra (pure Go,
// no cgo) for snapshot reading. The engine core stays
// dependency-free; a host pays for SCV only when it asks.
//
//	tools := scv.Tools(store, client) // engine.ToolDecl values
//	eng, _ := engine.New(ctx, ...,
//		engine.WithTools(append(engine.UseBuiltin(), tools...)...),
//	)

package scv

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// RemoteConfig points at an SCV HTTP service (`scv serve`).
type RemoteConfig struct {
	// Endpoint is the service base URL (scheme://host:port). The default
	// bind is http://127.0.0.1:7788.
	Endpoint string
	// Timeout bounds one HTTP request (the run-submission call, not the
	// run itself). Zero means 30s.
	Timeout time.Duration
	// PollInterval is the wait loop's status interval. Zero means 1s.
	PollInterval time.Duration
}

// Remote builds the SCV remote client.
func Remote(cfg RemoteConfig) (*Client, error) {
	return newClient(cfg)
}

// GraphConfig locates the SCV home whose snapshots the store reads.
type GraphConfig struct {
	// ScvHome is the SCV home directory. Empty resolves to ~/.scv.
	ScvHome string
	// RegistryPath overrides the analysis-dirs registry
	// (<ScvHome>/analysis-dirs.json by default).
	RegistryPath string
}

// Graphs builds the snapshot store: it scans the analysis-dirs registry
// plus <ScvHome>/analysis, looking for <root>/<repo>/structure.vg, and
// serves queries over every snapshot it finds (lazy-loaded, cached).
func Graphs(cfg GraphConfig) (*Store, error) {
	home := cfg.ScvHome
	if home == "" {
		u, err := os.UserHomeDir()
		if err != nil {
			return nil, fmt.Errorf("scv: resolve home: %w", err)
		}
		home = filepath.Join(u, ".scv")
	}
	registry := cfg.RegistryPath
	if registry == "" {
		registry = filepath.Join(home, "analysis-dirs.json")
	}
	return openStore(registry, filepath.Join(home, "analysis"))
}

// ErrNoSnapshots reports a store that found no structure.vg under any
// analysis root — the usual cause is that no SCV run has finished yet.
var ErrNoSnapshots = errors.New("scv: no structure.vg snapshots found (run an SCV analysis first)")
