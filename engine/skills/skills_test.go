package skills

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
)

// Given a SKILL.md with frontmatter, When Load parses it and Find
// looks skills up, Then name/description/body come from the file,
// Find matches by name, and a missing name reports not-ok.
func TestLoadAndParse(t *testing.T) {
	dir := t.TempDir()
	skillDir := filepath.Join(dir, "commit")
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	content := "---\nname: commit\ndescription: Write a good commit message\n---\n# Commit\nDo the thing.\n"
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}

	list, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 {
		t.Fatalf("expected 1 skill, got %d", len(list))
	}
	s := list[0]
	if s.Name != "commit" || s.Description != "Write a good commit message" {
		t.Fatalf("skill = %+v", s)
	}
	if !strings.Contains(s.Body, "Do the thing.") {
		t.Fatalf("body = %q", s.Body)
	}

	got, ok := Find(list, "commit")
	if !ok || got.Name != "commit" {
		t.Fatalf("Find = %+v ok=%v", got, ok)
	}
	if _, ok := Find(list, "missing"); ok {
		t.Fatal("Find(missing) should not be ok")
	}
}

// Given a body without frontmatter, When Parse runs,
// Then the supplied default name sticks and the whole body stays.
func TestParseWithoutFrontmatter(t *testing.T) {
	s := Parse("myname", []byte("just body text"))
	if s.Name != "myname" {
		t.Fatalf("name = %q", s.Name)
	}
	if s.Body != "just body text" {
		t.Fatalf("body = %q", s.Body)
	}
}

// Given a comma-separated args line, When Parse runs,
// Then each name becomes an arg with no descriptions.
func TestParseArgsCommaSeparated(t *testing.T) {
	s := Parse("myname", []byte("---\nargs: foo, bar, baz\n---\nbody"))
	if len(s.Args) != 3 {
		t.Fatalf("args = %+v", s.Args)
	}
	if s.Args[0].Name != "foo" || s.Args[1].Name != "bar" || s.Args[2].Name != "baz" {
		t.Fatalf("args = %+v", s.Args)
	}
	for _, a := range s.Args {
		if a.Description != "" {
			t.Fatalf("arg %q has unexpected description %q", a.Name, a.Description)
		}
	}
}

// Given YAML args with name: description entries, When Parse runs,
// Then each entry yields an arg with its description.
func TestParseArgsList(t *testing.T) {
	content := "---\nname: review\nargs:\n  - files: files to review\n  - depth: how deep to go\n---\nbody"
	s := Parse("myname", []byte(content))
	if len(s.Args) != 2 {
		t.Fatalf("args = %+v", s.Args)
	}
	if s.Args[0].Name != "files" || s.Args[0].Description != "files to review" {
		t.Fatalf("args[0] = %+v", s.Args[0])
	}
	if s.Args[1].Name != "depth" || s.Args[1].Description != "how deep to go" {
		t.Fatalf("args[1] = %+v", s.Args[1])
	}
}

// Given frontmatter without an args key, When Parse runs,
// Then Args stays nil.
func TestParseNoArgs(t *testing.T) {
	s := Parse("myname", []byte("---\nname: plain\n---\nbody"))
	if s.Args != nil {
		t.Fatalf("Args should be nil for files without args, got %+v", s.Args)
	}
}

// Given plugin command markdown without a frontmatter name, When the
// exported Parse runs, Then the default name sticks while description
// and body (with $ARGUMENTS) load normally.
func TestParseExported(t *testing.T) {
	s := Parse("myplugin:deploy", []byte("---\ndescription: Ship it\n---\nBody $ARGUMENTS"))
	if s.Name != "myplugin:deploy" {
		t.Fatalf("Name = %q, want %q", s.Name, "myplugin:deploy")
	}
	if s.Description != "Ship it" {
		t.Fatalf("Description = %q", s.Description)
	}
	if !strings.Contains(s.Body, "$ARGUMENTS") {
		t.Fatalf("Body = %q, want body containing $ARGUMENTS", s.Body)
	}
}

// Given a body with repeated placeholders and values of mixed types,
// When Expand fills it, Then every occurrence is substituted and
// non-string values stringify.
func TestExpand(t *testing.T) {
	s := Skill{
		Name: "greet",
		Body: "Hello {name}, you are {role}. Keep {name}.",
	}
	got := Expand(s, map[string]any{"name": "Ada", "role": 42})
	want := "Hello Ada, you are 42. Keep Ada."
	if got != want {
		t.Fatalf("Expand = %q, want %q", got, want)
	}
}

// Given a placeholder with no provided value, When Expand fills the
// body, Then the unknown placeholder is left verbatim.
func TestExpandUnknownPlaceholder(t *testing.T) {
	s := Skill{Body: "Hello {name} and {unknown}."}
	got := Expand(s, map[string]any{"name": "Ada"})
	want := "Hello Ada and {unknown}."
	if got != want {
		t.Fatalf("Expand = %q, want %q", got, want)
	}
}

// Given a loader whose SKILL.md changes between loads, When Load runs
// twice, Then each load reflects the file's current content.
func TestLoaderHotReload(t *testing.T) {
	dir := t.TempDir()
	skillDir := filepath.Join(dir, "task")
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(skillDir, "SKILL.md")
	if err := os.WriteFile(path, []byte("---\nname: task\ndescription: v1\n---\nbody v1"), 0o644); err != nil {
		t.Fatal(err)
	}

	l := NewLoader(dir)

	list, err := l.Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].Description != "v1" || !strings.Contains(list[0].Body, "body v1") {
		t.Fatalf("first load = %+v", list)
	}

	if err := os.WriteFile(path, []byte("---\nname: task\ndescription: v2\n---\nbody v2"), 0o644); err != nil {
		t.Fatal(err)
	}

	list, err = l.Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].Description != "v2" || !strings.Contains(list[0].Body, "body v2") {
		t.Fatalf("second load = %+v", list)
	}
}

// Given a skill under a root dir, When Load parses it,
// Then Source records the SKILL.md path.
func TestLoadSetsSource(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "my-skill")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("body"), 0o644); err != nil {
		t.Fatal(err)
	}
	list, err := Load(root)
	if err != nil || len(list) != 1 {
		t.Fatalf("load: %v %+v", err, list)
	}
	if want := filepath.Join(dir, "SKILL.md"); list[0].Source != want {
		t.Fatalf("Source = %q, want %q", list[0].Source, want)
	}
}

// Given a nested skill dir, a missing root, and a dangling symlink, When
// Load walks, Then nested dirs are found (dir name as default name), the
// missing root yields an empty quiet list, and the unreadable entry is
// skipped without error.
func TestLoadNestedAndUnreadable(t *testing.T) {
	root := t.TempDir()
	// Nested skill directories are walked; the directory name is the
	// default skill name.
	nested := filepath.Join(root, "group", "inner")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nested, "SKILL.md"), []byte("---\nname: inner\ndescription: d\n---\nbody"), 0o644); err != nil {
		t.Fatal(err)
	}
	list, err := Load(root)
	if err != nil || len(list) != 1 || list[0].Name != "inner" {
		t.Fatalf("Load = %+v %v", list, err)
	}

	// A missing root yields an empty list without error (walk skips it).
	if list, err := Load(filepath.Join(root, "missing")); err != nil || len(list) != 0 {
		t.Fatalf("missing root = %+v %v", list, err)
	}

	// An entry whose stat fails (dangling symlink) is skipped.
	if err := os.Symlink(filepath.Join(root, "nowhere"), filepath.Join(root, "dangling")); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(root); err != nil {
		t.Fatalf("dangling symlink: %v", err)
	}
}

// Given YAML args including an entry without a colon, When Load parses,
// Then name/description entries become args and the bare one is skipped.
func TestSkillFrontmatterVariants(t *testing.T) {
	root := t.TempDir()
	// YAML argument list; entries without a colon are skipped.
	if err := os.MkdirAll(filepath.Join(root, "listy"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "listy", "SKILL.md"), []byte(`---
name: listy
description: has args
args:
  - target: where to look
  - pattern: what to match
  - nodesc
---
body`), 0o644); err != nil {
		t.Fatal(err)
	}
	list, err := Load(root)
	if err != nil || len(list) != 1 {
		t.Fatalf("Load = %+v %v", list, err)
	}
	args := list[0].Args
	if len(args) != 2 || args[0].Name != "target" || args[1].Description != "what to match" {
		t.Fatalf("args = %+v", args)
	}
}

// Given an in-memory FS with skill dirs, a non-skill file, and a dir
// without SKILL.md, When LoadFS runs, Then only the SKILL.md dirs load
// (frontmatter name or dir-name fallback) with builtin/ sources.
func TestLoadFS(t *testing.T) {
	fsys := fstest.MapFS{
		"alpha/SKILL.md":  &fstest.MapFile{Data: []byte("---\nname: alpha\ndescription: a\n---\nALPHA BODY")},
		"beta/SKILL.md":   &fstest.MapFile{Data: []byte("BETA BODY")}, // no frontmatter: dir name is the name
		"README.md":       &fstest.MapFile{Data: []byte("not a skill dir")},
		"gamma/other.txt": &fstest.MapFile{Data: []byte("no SKILL.md here")},
	}
	list, err := LoadFS(fsys)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 {
		t.Fatalf("list = %+v", list)
	}
	if list[0].Name != "alpha" || list[0].Description != "a" || list[0].Body != "ALPHA BODY" {
		t.Fatalf("alpha = %+v", list[0])
	}
	if list[0].Source != "builtin/alpha" {
		t.Fatalf("alpha source = %q", list[0].Source)
	}
	if list[1].Name != "beta" || list[1].Body != "BETA BODY" || list[1].Source != "builtin/beta" {
		t.Fatalf("beta = %+v", list[1])
	}
}
