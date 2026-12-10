// Config-root isolation (spec 2026-12-09 §6.3): server embedders derive
// every host-level path from a configured root instead of the operator's
// home, or drop the host layers entirely. The OS home is untouched under
// either posture.

package agentbuild

import (
	"os"
	"path/filepath"

	"github.com/projanvil/woca/engine/plugins"
)

// hostEnv is the resolved home posture every host-level layer derives
// from. home == "" means NO host layers at all (WithoutHostImports);
// imports switches the claudeenv import pipeline (~/.claude skills sync
// and the Claude MCP import).
type hostEnv struct {
	home    string
	imports bool
}

// resolveHostEnv derives the posture from the options: a ConfigRoot
// re-roots everything (its own .woca/.claude trees, imports off); NoHostImports
// drops the host layers entirely (workdir-scoped layers only); the
// default is the CLI posture (OS home, imports on).
func resolveHostEnv(opts *Options) hostEnv {
	switch {
	case opts.NoHostImports:
		return hostEnv{}
	case opts.ConfigRoot != "":
		return hostEnv{home: opts.ConfigRoot, imports: false}
	default:
		home, err := os.UserHomeDir()
		if err != nil {
			return hostEnv{} // no home resolvable: no host layers
		}
		return hostEnv{home: home, imports: true}
	}
}

// wocaRootOf returns the .woca root under env's home ("" without one).
func (e hostEnv) wocaRoot() string {
	if e.home == "" {
		return ""
	}
	return filepath.Join(e.home, ".woca")
}

// pluginsRoot returns the marketplace-plugin root under env's home (""
// without one — the import-free embedding loads no plugins at all).
func (e hostEnv) pluginsRoot() string {
	return plugins.RootUnder(e.home)
}

// userSettingsPath returns the user settings.json path ("" without a
// host layer).
func (e hostEnv) userSettingsPath() string {
	root := e.wocaRoot()
	if root == "" {
		return ""
	}
	return filepath.Join(root, "settings.json")
}
