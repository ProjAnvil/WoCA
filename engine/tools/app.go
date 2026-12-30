package tools

import (
	"context"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"

	coretools "github.com/projanvil/langchain-golang/core/tools"

	"github.com/projanvil/woca/engine/platform/executor"
)

// AppsDir is the workspace-relative directory interactive apps live in. The
// chat card renders only files under it, the tool writes only there, and
// the serving side's read confinement (internal/server workspaceapi.go)
// derives its prefix from the same constant — one contract, both modules.
const AppsDir = ".woca/apps"

// appsDefaultMaxBytes bounds one app when the caller passes no limit. It
// matches the default of the engine/settings apps-max-bytes key; wherever
// settings flow in, that value is the source of truth.
const appsDefaultMaxBytes = 256 << 10

// appsTitleMaxRunes bounds the card title the model supplies.
const appsTitleMaxRunes = 80

// appSlugPattern is the slug grammar: 1-64 characters of a-z, 0-9 and -,
// starting with a letter or digit. The same slug rewrites the same file, so
// iterating an app is idempotent.
var appSlugPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)

const appWriteDescription = `Write a complete, self-contained HTML app the chat renders as an interactive card. html is the entire document: all CSS and JavaScript inline, no external scripts, styles, fonts, images, or fetch/XHR — the preview runs fully offline and network requests are blocked. The preview has no persistent storage (no localStorage/cookies): keep state in JavaScript memory and expect a reload to reset it. Make it interactive when that helps — sliders, filters, steppers — keep controls keyboard-operable with units labeled, and let content size the page naturally (the card auto-fits the app's height). slug names the file under .woca/apps/ (lowercase letters, digits, dashes); the same slug replaces the same app, so reuse it to iterate. title is the human-readable card heading.`

type appWriteArgs struct {
	Title string `json:"title" desc:"Human-readable heading shown on the embedded card (1-80 characters)"`
	Slug  string `json:"slug" desc:"File name under .woca/apps/ — lowercase letters, digits and dashes, e.g. cost-explorer"`
	Html  string `json:"html" desc:"Complete HTML document: all CSS and JavaScript inline, no external resources"`
}

// AppWriteTool builds the interactive-app writer: a validating, undo-tracked
// write confined to .woca/apps/ under the run workspace. It is registered by
// host assembly (serve, TUI), not the default tool layer — the tool only
// makes sense where a surface renders the card, so presence is the host's
// decision (the apps-enabled switch resolves exactly here). maxBytes <= 0
// falls back to appsDefaultMaxBytes. Like Write, the file lands through the
// run executor so per-run sandboxes and FileHistory undo apply; unlike Write,
// the destination is pinned to the run workspace root (never a worktree) so
// the chat card can always fetch the file back from the session workspace.
func AppWriteTool(d *Dir, fh *FileHistory, maxBytes int, execFor func(context.Context) executor.Executor) coretools.Tool {
	if maxBytes <= 0 {
		maxBytes = appsDefaultMaxBytes
	}
	t := MustTool(coretools.FromFunc("AppWrite", appWriteDescription,
		func(ctx context.Context, a appWriteArgs) (coretools.Result, error) {
			title := strings.TrimSpace(a.Title)
			if title == "" || utf8.RuneCountInString(title) > appsTitleMaxRunes {
				return coretools.Result{}, fmt.Errorf("title is required (1-%d characters)", appsTitleMaxRunes)
			}
			if !appSlugPattern.MatchString(a.Slug) {
				return coretools.Result{}, fmt.Errorf("slug must be 1-64 characters of a-z, 0-9, -")
			}
			if a.Html == "" {
				return coretools.Result{}, fmt.Errorf("app content is required")
			}
			if !utf8.ValidString(a.Html) {
				return coretools.Result{}, fmt.Errorf("app content is not valid UTF-8")
			}
			if len(a.Html) > maxBytes {
				return coretools.Result{}, fmt.Errorf("app content is %d bytes, over the %d-byte limit", len(a.Html), maxBytes)
			}
			// BaseFor, not For: the app belongs to the run workspace itself,
			// not a worktree the run happens to be inside — the chat card
			// fetches it relative to the workspace the session shows.
			rel := AppsDir + "/" + a.Slug + ".html"
			path := filepath.Join(d.BaseFor(ctx), filepath.FromSlash(rel))
			x := execFor(ctx)
			before, _ := x.ReadFile(ctx, path) // nil when absent: creation
			if err := x.MkdirAll(ctx, filepath.Dir(path), 0o755); err != nil {
				return coretools.Result{}, fmt.Errorf("app write %s: %w", rel, err)
			}
			if err := x.WriteFile(ctx, path, []byte(a.Html), 0o644); err != nil {
				return coretools.Result{}, fmt.Errorf("app write %s: %w", rel, err)
			}
			fh.Record(ctx, path, before, []byte(a.Html))
			return coretools.Result{Content: fmt.Sprintf("Wrote app %q (%d bytes) to %s", title, len(a.Html), rel)}, nil
		}))
	return t
}
