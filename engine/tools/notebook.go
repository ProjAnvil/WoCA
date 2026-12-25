package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	coretools "github.com/projanvil/langchain-golang/core/tools"

	"github.com/projanvil/woca/engine/platform/executor"
)

const notebookEditDescription = `Replace the source of one cell in a Jupyter notebook (.ipynb). Identify the cell by cell_id (which takes precedence) or cell_index (0-based); fails when the id is not found or the index is out of range. new_source is the cell's entire new source.`

type notebookEditArgs struct {
	NotebookPath string `json:"notebook_path"`
	CellID       string `json:"cell_id,omitempty"`
	CellIndex    int    `json:"cell_index,omitempty"`
	NewSource    string `json:"new_source"`
}

func notebookEditTool(d *Dir, fh *FileHistory, execFor func(context.Context) executor.Executor) coretools.Tool {
	t := MustTool(coretools.FromFunc("NotebookEdit", notebookEditDescription,
		func(ctx context.Context, a notebookEditArgs) (coretools.Result, error) {
			path := resolvePath(d.For(ctx), a.NotebookPath)
			x := execFor(ctx)
			data, err := x.ReadFile(ctx, path)
			if err != nil {
				return coretools.Result{}, fmt.Errorf("notebook %s: %w", a.NotebookPath, err)
			}
			var nb struct {
				Cells []struct {
					ID     string `json:"id"`
					Source any    `json:"source"`
					Type   string `json:"cell_type"`
				} `json:"cells"`
			}
			if err := json.Unmarshal(data, &nb); err != nil {
				return coretools.Result{}, fmt.Errorf("parse notebook %s: %w", a.NotebookPath, err)
			}

			idx := -1
			if a.CellID != "" {
				for i, c := range nb.Cells {
					if c.ID == a.CellID {
						idx = i
						break
					}
				}
				if idx == -1 {
					return coretools.Result{}, fmt.Errorf("cell_id %q not found", a.CellID)
				}
			} else {
				idx = a.CellIndex
				if idx < 0 || idx >= len(nb.Cells) {
					return coretools.Result{}, fmt.Errorf("cell_index %d out of range (0-%d)", a.CellIndex, len(nb.Cells)-1)
				}
			}

			nb.Cells[idx].Source = splitLines(a.NewSource)
			out, err := json.MarshalIndent(nb, "", "  ")
			if err != nil {
				return coretools.Result{}, err
			}
			if err := x.WriteFile(ctx, path, out, 0o644); err != nil {
				return coretools.Result{}, fmt.Errorf("write notebook %s: %w", a.NotebookPath, err)
			}
			fh.Record(ctx, path, data, out)
			return coretools.Result{Content: fmt.Sprintf("Edited cell %d in %s", idx, a.NotebookPath)}, nil
		}))
	return t
}

// splitLines converts a string into the ipynb "source" representation: a list
// of lines (each newline-terminated) so round-trips preserve line structure.
func splitLines(s string) []string {
	if s == "" {
		return []string{}
	}
	lines := strings.SplitAfter(s, "\n")
	if lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}
