package tools

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"

	coretools "github.com/projanvil/langchain-golang/core/tools"

	"github.com/projanvil/woca/engine/platform/executor"
)

const readDescription = `Read a UTF-8 text file and return its content with 1-based line numbers. Without limit, the whole file is returned; with limit, at most limit lines come back, ending with a "... (truncated; N lines total)" note when lines remain. offset skips leading lines (line 20 is offset 19) and a past-EOF offset yields empty output. Use limit on large files instead of reading them whole.

Reading an image file (.png, .jpg, .jpeg, .gif, .webp) attaches it to the tool result as an image block the model can see — use it for screenshots, diagrams, and photos; do not read images as text.`

type readArgs struct {
	FilePath string `json:"file_path" desc:"Path of the file, relative to the working directory or absolute"`
	Offset   int    `json:"offset,omitempty" desc:"Number of leading lines to skip; line N is offset N-1"`
	Limit    int    `json:"limit,omitempty" desc:"Maximum number of lines to return; omit for the whole file"`
}

func readTool(d *Dir, execFor func(context.Context) executor.Executor) coretools.Tool {
	t := MustTool(coretools.FromFunc("Read", readDescription,
		func(ctx context.Context, a readArgs) (coretools.Result, error) {
			path := resolvePath(d.For(ctx), a.FilePath)
			if IsImagePath(a.FilePath) {
				data, err := execFor(ctx).ReadFile(ctx, path)
				if err != nil {
					return coretools.Result{Content: fmt.Sprintf("Error: %s is not readable as an image: %v", a.FilePath, err)}, nil
				}
				p, err := ProcessImageData(data)
				if err != nil {
					return coretools.Result{Content: fmt.Sprintf("Error: %s is not readable as an image: %v", a.FilePath, err)}, nil
				}
				content, meta := FormatImageResult(a.FilePath, p)
				return coretools.Result{Content: content, Metadata: meta}, nil
			}
			data, err := execFor(ctx).ReadFile(ctx, path)
			if err != nil {
				return coretools.Result{}, fmt.Errorf("read %s: %w", a.FilePath, err)
			}
			lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")

			start := max(a.Offset, 0)
			end := len(lines)
			if a.Limit > 0 {
				end = min(start+a.Limit, len(lines))
			}
			if start > len(lines) {
				start = len(lines)
			}
			slice := lines[start:end]

			truncated := end < len(lines)
			var b strings.Builder
			for i, line := range slice {
				fmt.Fprintf(&b, "%6d\t%s\n", start+i+1, line)
			}
			if truncated {
				fmt.Fprintf(&b, "... (truncated; %d lines total)\n", len(lines))
			}
			return coretools.Result{Content: b.String()}, nil
		}))
	return t
}

const writeDescription = `Write a file with the given content, creating parent directories as needed. Overwrites an existing file entirely — content is the complete new file, not a patch. Prefer Edit for changing part of an existing file.`

type writeArgs struct {
	FilePath string `json:"file_path"`
	Content  string `json:"content"`
}

func writeTool(d *Dir, fh *FileHistory, execFor func(context.Context) executor.Executor) coretools.Tool {
	t := MustTool(coretools.FromFunc("Write", writeDescription,
		func(ctx context.Context, a writeArgs) (coretools.Result, error) {
			path := resolvePath(d.For(ctx), a.FilePath)
			x := execFor(ctx)
			before, _ := x.ReadFile(ctx, path) // nil when absent: creation
			if err := x.MkdirAll(ctx, filepath.Dir(path), 0o755); err != nil {
				return coretools.Result{}, fmt.Errorf("write %s: %w", a.FilePath, err)
			}
			if err := x.WriteFile(ctx, path, []byte(a.Content), 0o644); err != nil {
				return coretools.Result{}, fmt.Errorf("write %s: %w", a.FilePath, err)
			}
			fh.Record(ctx, path, before, []byte(a.Content))
			return coretools.Result{Content: fmt.Sprintf("Wrote %d bytes to %s", len(a.Content), a.FilePath)}, nil
		}))
	return t
}

const editDescription = `Replace old_string with new_string in an existing file. old_string must match the file exactly, including whitespace and indentation, and appear exactly once; set replace_all to replace every occurrence instead. Fails when old_string is not found or is not unique — on failure, Read the file, copy the exact text, and widen old_string with surrounding lines until it is unique. The file must already exist; use Write to create it.`

type editArgs struct {
	FilePath   string `json:"file_path" desc:"Path of the file to edit, relative to the working directory or absolute"`
	OldString  string `json:"old_string" desc:"Text to replace; must match exactly (whitespace included) and be unique unless replace_all is set"`
	NewString  string `json:"new_string" desc:"Replacement text"`
	ReplaceAll bool   `json:"replace_all,omitempty" desc:"Replace every occurrence instead of requiring a unique old_string"`
}

func editTool(d *Dir, fh *FileHistory, execFor func(context.Context) executor.Executor) coretools.Tool {
	t := MustTool(coretools.FromFunc("Edit", editDescription,
		func(ctx context.Context, a editArgs) (coretools.Result, error) {
			path := resolvePath(d.For(ctx), a.FilePath)
			x := execFor(ctx)
			data, err := x.ReadFile(ctx, path)
			if err != nil {
				return coretools.Result{}, fmt.Errorf("edit %s: %w", a.FilePath, err)
			}
			content := string(data)
			count := strings.Count(content, a.OldString)
			if count == 0 {
				return coretools.Result{}, fmt.Errorf("old_string not found in %s", a.FilePath)
			}
			if count > 1 && !a.ReplaceAll {
				return coretools.Result{}, fmt.Errorf("old_string appears %d times in %s; use replace_all or make it unique", count, a.FilePath)
			}
			replaced := strings.ReplaceAll(content, a.OldString, a.NewString)
			if err := x.WriteFile(ctx, path, []byte(replaced), 0o644); err != nil {
				return coretools.Result{}, fmt.Errorf("edit %s: %w", a.FilePath, err)
			}
			fh.Record(ctx, path, data, []byte(replaced))
			note := "1 occurrence"
			if a.ReplaceAll && count > 1 {
				note = fmt.Sprintf("%d occurrences", count)
			}
			return coretools.Result{Content: fmt.Sprintf("Edited %s (%s)", a.FilePath, note)}, nil
		}))
	return t
}

// resolvePath resolves a tool-supplied path against the harness working
// directory.
func resolvePath(baseWorkdir, path string) string {
	if filepath.IsAbs(path) {
		return filepath.Clean(path)
	}
	return filepath.Join(baseWorkdir, path)
}
