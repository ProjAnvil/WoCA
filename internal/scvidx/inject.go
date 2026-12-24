// inject.go moves a finished SCV run's documents into the memory engine at
// workspace scope: purge older woca:scv memories, then remember each doc
// and a one-line manifest.

package scvidx

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/projanvil/woca/engine/memory"
)

// SourceTag marks every memory this package injects — the purge key that
// keeps re-indexes from stacking duplicates. It follows the existing
// source vocabulary (woca:tool, woca:panel, woca:cmd, woca:migration).
const SourceTag = "woca:scv"

// DocTags are the tags on every injected document memory.
var DocTags = []string{"scv", "code-index"}

// MaxDocBytes caps one injected document (a defensive bound; SCV's four
// documents are typically a few KiB each).
const MaxDocBytes = 128 * 1024

// docNames orders the documents worth remembering: the file index is the
// coarsest map, the architecture the deepest structure. Everything SCV
// produced that matches these stems is injected, unknown stems included.
var docNames = []string{"SUMMARY", "ARCHITECTURE", "README", "FILE_INDEX"}

// InjectResult reports what one injection pass did.
type InjectResult struct {
	// Forgotten counts the previous scv memories purged before the new
	// documents went in.
	Forgotten int
	// Stored counts memories Remember accepted (an empty id from the
	// attention gate is a drop, counted separately).
	Stored int
	// Dropped counts attention-gate drops.
	Dropped int
}

// Inject moves a finished run's documents into the memory engine at the
// workspace scope: it first forgets this workspace's older woca:scv
// memories, then remembers each document (header + tags) and a one-line
// manifest. A skipped run (HEAD unchanged) injects nothing — the purge
// is also skipped so an unchanged codebase keeps its memories.
func Inject(ctx context.Context, eng memory.Engine, workspace string, res RunResult, project string) (InjectResult, error) {
	out := InjectResult{}
	if eng == nil {
		return out, fmt.Errorf("scv: inject: no memory engine")
	}
	if res.State != StateDone {
		return out, nil
	}

	forgotten, err := purge(ctx, eng, workspace)
	if err != nil {
		return out, fmt.Errorf("scv: purge old index memories: %w", err)
	}
	out.Forgotten = forgotten

	docs := collectDocs(res)
	stored, dropped := 0, 0
	for _, d := range docs {
		data, err := readDoc(d.path)
		if err != nil {
			return out, fmt.Errorf("scv: read %s: %w", d.path, err)
		}
		content := fmt.Sprintf("SCV code index %s — %s\n\n%s", project, d.name, data)
		id, err := eng.Remember(ctx, workspace, content, append(append([]string{}, DocTags...), "doc:"+strings.ToLower(d.name)), SourceTag)
		if err != nil {
			return out, fmt.Errorf("scv: remember %s: %w", d.name, err)
		}
		if id == "" {
			dropped++ // the attention gate judged it a duplicate
			continue
		}
		stored++
	}

	manifest := fmt.Sprintf("SCV code index %s: %d documents stored (%s). Graph snapshot at %s.",
		project, len(docs), docStems(docs), filepath.Join(res.OutputDir, "structure.vg"))
	if _, err := eng.Remember(ctx, workspace, manifest, DocTags, SourceTag); err != nil {
		return out, fmt.Errorf("scv: remember manifest: %w", err)
	}
	out.Stored = stored + 1
	out.Dropped = dropped
	return out, nil
}

// purge forgets every memory in the workspace whose source is SourceTag
// (List newest-first, paged like the migrate importer).
func purge(ctx context.Context, eng memory.Engine, workspace string) (int, error) {
	n := 0
	const page = 200
	for offset := 0; ; offset += page {
		hits, err := eng.List(ctx, workspace, "", page, offset)
		if err != nil {
			return n, err
		}
		if len(hits) == 0 {
			return n, nil
		}
		for _, h := range hits {
			if h.Source != SourceTag {
				continue
			}
			if err := eng.Forget(ctx, h.ID); err != nil {
				return n, err
			}
			n++
		}
		if len(hits) < page {
			return n, nil
		}
	}
}

// doc is one SCV document file selected for injection.
type doc struct {
	name string // display stem, e.g. ARCHITECTURE
	path string // absolute path
}

// collectDocs selects the analysis documents in priority order, keeping
// whatever exists of the four known stems plus any other markdown the
// run left beside them.
func collectDocs(res RunResult) []doc {
	var out []doc
	seen := map[string]bool{}
	for _, stem := range docNames {
		for _, p := range res.Docs {
			if seen[p] {
				continue
			}
			if strings.EqualFold(docStem(p), stem) {
				seen[p] = true
				out = append(out, doc{name: strings.ToUpper(docStem(p)), path: p})
			}
		}
	}
	for _, p := range res.Docs {
		if !seen[p] && strings.EqualFold(filepath.Ext(p), ".md") {
			seen[p] = true
			out = append(out, doc{name: strings.ToUpper(docStem(p)), path: p})
		}
	}
	return out
}

// docStem is the file name without extension.
func docStem(p string) string {
	base := filepath.Base(p)
	return strings.TrimSuffix(base, filepath.Ext(base))
}

// docStems lists display names, comma-joined for the manifest.
func docStems(docs []doc) string {
	stems := make([]string, 0, len(docs))
	for _, d := range docs {
		stems = append(stems, d.name)
	}
	return strings.Join(stems, ", ")
}

// readDoc reads one document, capped at MaxDocBytes.
func readDoc(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	buf := make([]byte, MaxDocBytes+1)
	n, err := f.Read(buf)
	if err != nil && n == 0 {
		return "", err
	}
	if n > MaxDocBytes {
		n = MaxDocBytes
	}
	return string(buf[:n]), nil
}
