package ladym

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	_ "modernc.org/sqlite" // database/sql driver name "sqlite"

	"github.com/projanvil/langchain-golang/core/language"
)

func testInput(t *testing.T) buildInput {
	t.Helper()
	return buildInput{
		EngineEnabled:    true,
		DBPath:           filepath.Join(t.TempDir(), "mem.db"),
		DefaultWorkspace: "/ws/test",
		Embedding:        "hashing",
		LLM:              "none",
	}
}

// Given a build input with the engine disabled, When build runs, Then it
// returns an error.
func TestBuildDisabled(t *testing.T) {
	in := testInput(t)
	in.EngineEnabled = false
	if _, err := build(in); err == nil {
		t.Fatal("build should fail when disabled")
	}
}

// Given a fresh embedded engine, When a fact is remembered and then
// recalled, listed, counted, and forgotten (with one episode recorded along
// the way), Then recall returns the fact with layer and type set, other
// workspaces return nothing, stats count the semantic fact and later the
// episode, and after the forget only the episode remains.
func TestRememberRecallListStatsForget(t *testing.T) {
	eng, err := build(testInput(t))
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()
	ctx := t.Context()

	id, err := eng.Remember(ctx, "/ws/test", "auth uses JWT with 24h expiry", []string{"auth"}, "test")
	if err != nil {
		t.Fatal(err)
	}
	if id == "" {
		t.Fatal("Remember returned empty id")
	}
	hits, err := eng.Recall(ctx, "how does auth work", "/ws/test", 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) == 0 {
		t.Fatal("Recall found nothing after Remember")
	}
	if hits[0].Layer == "" || hits[0].Type == "" {
		t.Fatalf("hit missing layer/type: %+v", hits[0])
	}
	other, err := eng.Recall(ctx, "how does auth work", "/ws/other", 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(other) != 0 {
		t.Fatalf("other workspace should be empty, got %d", len(other))
	}
	items, err := eng.List(ctx, "/ws/test", "", 10, 0)
	if err != nil || len(items) != 1 {
		t.Fatalf("List = %v, %v", items, err)
	}
	st, err := eng.Stats(ctx, "/ws/test")
	if err != nil {
		t.Fatal(err)
	}
	if st.Total != 1 || st.Layers["L2_semantic"] != 1 {
		t.Fatalf("Stats = %+v", st)
	}
	if err := eng.RecordEvent(ctx, "/ws/test", "woca", "run", "test", "success"); err != nil {
		t.Fatal(err)
	}
	if err := eng.Forget(ctx, id); err != nil {
		t.Fatal(err)
	}
	st2, _ := eng.Stats(ctx, "/ws/test")
	if st2.Total != 1 { // the episode remains
		t.Fatalf("after Forget: %+v", st2)
	}
}

// Given resolveEmbedding inputs covering inherit against the official
// OpenAI base, a chat-only base, an explicit embedding key, and no usable
// credentials, plus explicit openai with two keys, When each case resolves,
// Then official bases yield openai/text-embedding-3-small, chat-only bases
// and bare inherit fall back to hashing, an explicit embedding key forces
// openai with that key, and the embedding key outranks the OpenAI key.
func TestResolveEmbeddingInherit(t *testing.T) {
	// inherit + official OpenAI base (or no base = official default) + key → openai
	p, m, u, k := resolveEmbedding(buildInput{
		Embedding: "inherit", OpenAIKey: "sk-1", OpenAIBaseURL: "https://api.openai.com/v1",
	})
	if p != "openai" || m != "text-embedding-3-small" || u != "https://api.openai.com/v1" || k != "sk-1" {
		t.Fatalf("inherit/official = %q %q %q %q", p, m, u, k)
	}
	p, _, _, k = resolveEmbedding(buildInput{Embedding: "inherit", OpenAIKey: "sk-1"})
	if p != "openai" || k != "sk-1" {
		t.Fatalf("inherit/default-base = %q %q, want openai sk-1", p, k)
	}
	// inherit + chat-only OpenAI-compatible endpoint (deepseek et al.) → hashing
	// (their /embeddings 404s and would break engine startup)
	p, _, _, _ = resolveEmbedding(buildInput{
		Embedding: "inherit", OpenAIKey: "sk-1", OpenAIBaseURL: "https://api.deepseek.com",
	})
	if p != "hashing" {
		t.Fatalf("inherit/chat-only = %q, want hashing", p)
	}
	// explicit embedding key overrides the endpoint check (user knows best)
	p, _, _, k = resolveEmbedding(buildInput{
		Embedding: "inherit", OpenAIBaseURL: "https://api.deepseek.com", EmbeddingAPIKey: "sk-embed",
	})
	if p != "openai" || k != "sk-embed" {
		t.Fatalf("inherit/explicit-key = %q %q, want openai sk-embed", p, k)
	}
	// inherit with nothing usable → hashing
	p, _, _, _ = resolveEmbedding(buildInput{Embedding: "inherit"})
	if p != "hashing" {
		t.Fatalf("inherit/none = %q, want hashing", p)
	}
	// explicit openai keeps the key-precedence rule
	_, _, _, k = resolveEmbedding(buildInput{
		Embedding: "openai", OpenAIKey: "sk-old", EmbeddingAPIKey: "sk-new",
	})
	if k != "sk-new" {
		t.Fatalf("explicit key should win, got %q", k)
	}
}

// TestBuildInheritChatOnlyEndpointFallsBackToHashing reproduces the
// deepseek-style startup failure: inherit + a chat-completions-only base
// used to probe the missing /embeddings endpoint and kill the whole engine.
//
// Given an inherit embedding config against a chat-completions-only base
// (deepseek-style, whose /embeddings 404s), When the engine builds, Then it
// falls back to hashing instead of failing startup, and offline
// Remember/Recall works.
func TestBuildInheritChatOnlyEndpointFallsBackToHashing(t *testing.T) {
	eng, err := build(buildInput{
		EngineEnabled:    true,
		DBPath:           filepath.Join(t.TempDir(), "mem.db"),
		DefaultWorkspace: "/ws",
		Embedding:        "inherit",
		LLM:              "none",
		OpenAIKey:        "sk-deepseek",
		OpenAIBaseURL:    "https://api.deepseek.com",
	})
	if err != nil {
		t.Fatalf("build should fall back to hashing, got: %v", err)
	}
	defer eng.Close()
	if _, err := eng.Remember(t.Context(), "/ws", "auth uses JWT", nil, "t"); err != nil {
		t.Fatal(err)
	}
	hits, err := eng.Recall(t.Context(), "auth", "/ws", 5)
	if err != nil || len(hits) == 0 {
		t.Fatalf("hashing engine should work offline: %v %v", hits, err)
	}
}

// Given a built engine with a known db path, When Description renders,
// Then it mentions that path.
func TestDescriptionMentionsDB(t *testing.T) {
	in := testInput(t)
	eng, err := build(in)
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()
	if !strings.Contains(eng.Description(), in.DBPath) {
		t.Fatalf("Description = %q", eng.Description())
	}
}

// Given a tilde-prefixed path and an absolute path, When ExpandHome runs,
// Then the tilde expands under HOME while the absolute path passes through
// unchanged.
func TestExpandHome(t *testing.T) {
	if got := ExpandHome("~/x/y.db"); !strings.HasSuffix(got, "x/y.db") || strings.Contains(got, "~") {
		t.Fatalf("ExpandHome(~/x/y.db) = %q", got)
	}
	if got := ExpandHome("/abs/path.db"); got != "/abs/path.db" {
		t.Fatalf("absolute passthrough broken: %q", got)
	}
}

// Given a build input with an empty default workspace, When build runs,
// Then it is rejected with an error.
func TestBuildRejectsEmptyDefaultWorkspace(t *testing.T) {
	in := testInput(t)
	in.DefaultWorkspace = ""
	if _, err := build(in); err == nil {
		t.Fatal("build should reject an empty default workspace")
	}
}

// Given an engine whose default workspace is /ws/A, When writes target
// /ws/B explicitly and then with an empty workspace, Then the explicit
// writes land in /ws/B (stats and recall confirm, nothing leaks into
// /ws/A) and the empty-workspace write falls back to the default /ws/A.
func TestWorkspaceWriteIsolation(t *testing.T) {
	in := testInput(t)
	in.DefaultWorkspace = "/ws/A"
	eng, err := build(in)
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()
	ctx := t.Context()

	// Writes into a non-default workspace must land in that workspace, not
	// silently in the engine's default.
	id, err := eng.Remember(ctx, "/ws/B", "auth uses JWT with 24h expiry", []string{"auth"}, "test")
	if err != nil {
		t.Fatal(err)
	}
	if id == "" {
		t.Fatal("Remember returned empty id")
	}
	if err := eng.RecordEvent(ctx, "/ws/B", "woca", "run", "ran the suite", "success"); err != nil {
		t.Fatal(err)
	}

	stB, err := eng.Stats(ctx, "/ws/B")
	if err != nil {
		t.Fatal(err)
	}
	if stB.Total != 2 || stB.Layers["L1_episodic"] != 1 || stB.Layers["L2_semantic"] != 1 {
		t.Fatalf("Stats(/ws/B) = %+v, want 1 episodic + 1 semantic", stB)
	}
	stA, err := eng.Stats(ctx, "/ws/A")
	if err != nil {
		t.Fatal(err)
	}
	if stA.Total != 0 {
		t.Fatalf("Stats(/ws/A) = %+v, want empty", stA)
	}

	hitsB, err := eng.Recall(ctx, "how does auth work", "/ws/B", 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(hitsB) == 0 {
		t.Fatal("Recall in /ws/B found nothing")
	}
	hitsA, err := eng.Recall(ctx, "how does auth work", "/ws/A", 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(hitsA) != 0 {
		t.Fatalf("Recall in /ws/A leaked %d hits from /ws/B", len(hitsA))
	}

	// A write with no explicit workspace must land in the default workspace
	// even after the engine was retargeted to /ws/B and back.
	if _, err := eng.Remember(ctx, "", "default workspace write", nil, "test"); err != nil {
		t.Fatal(err)
	}
	stA2, err := eng.Stats(ctx, "/ws/A")
	if err != nil {
		t.Fatal(err)
	}
	if stA2.Total != 1 || stA2.Layers["L2_semantic"] != 1 {
		t.Fatalf("Stats(/ws/A) after default write = %+v", stA2)
	}
}

// Given an episode persisted via RecordEvent, When Remember is called with
// the episode's identical composed content inside the attention gate's
// dedup window, Then the gate drops the write and Remember surfaces an
// empty id (never a phantom id), leaving stats at the one episode and no
// semantic fact.
func TestRememberGateDropReturnsEmptyID(t *testing.T) {
	eng, err := build(testInput(t))
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()
	ctx := t.Context()

	// RecordEvent persists the episodic tuple as
	// "agent=.. | action=.. | observation=.. | outcome=..". Remembering
	// identical content within the attention gate's dedup window (1h) is
	// dropped by the gate and must surface as an empty id — never a phantom
	// id for a memory that was not persisted.
	if err := eng.RecordEvent(ctx, "/ws/test", "woca", "run", "auth uses JWT with 24h expiry", "success"); err != nil {
		t.Fatal(err)
	}
	st, err := eng.Stats(ctx, "/ws/test")
	if err != nil {
		t.Fatal(err)
	}
	if st.Total != 1 {
		t.Fatalf("setup memory.Stats = %+v", st)
	}

	dup := "agent=woca | action=run | observation=auth uses JWT with 24h expiry | outcome=success"
	id, err := eng.Remember(ctx, "/ws/test", dup, nil, "test")
	if err != nil {
		t.Fatal(err)
	}
	if id != "" {
		t.Fatalf("gate-dropped Remember returned phantom id %q", id)
	}

	st2, err := eng.Stats(ctx, "/ws/test")
	if err != nil {
		t.Fatal(err)
	}
	if st2.Total != 1 || st2.Layers["L2_semantic"] != 0 {
		t.Fatalf("after gate drop memory.Stats = %+v, want the episode only", st2)
	}
}

// Given an engine hammered by concurrent semantic writers, episodic
// writers, and readers across two workspaces (8 rounds each), When the
// goroutines finish, Then no call errored and every write landed: /ws/A
// holds 8 semantic + 8 episodic, /ws/B holds 8 semantic.
func TestConcurrentWorkspaces(t *testing.T) {
	in := testInput(t)
	in.DefaultWorkspace = "/ws/A"
	eng, err := build(in)
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()
	ctx := t.Context()

	const perWS = 8
	var wg sync.WaitGroup
	for i := range perWS {
		wg.Go(func() { // writer into workspace A
			id, err := eng.Remember(ctx, "/ws/A", fmt.Sprintf("fact number %d about auth flows", i), nil, "race")
			if err != nil || id == "" {
				t.Errorf("A write %d: id=%q err=%v", i, id, err)
			}
		})
		wg.Go(func() { // writer into workspace B
			id, err := eng.Remember(ctx, "/ws/B", fmt.Sprintf("resolver number %d for graphql queries", i), nil, "race")
			if err != nil || id == "" {
				t.Errorf("B write %d: id=%q err=%v", i, id, err)
			}
		})
		wg.Go(func() { // episodic writers race the semantic writers
			if err := eng.RecordEvent(ctx, "/ws/A", "woca", "run", fmt.Sprintf("episode %d for auth work", i), "success"); err != nil {
				t.Errorf("A event %d: %v", i, err)
			}
		})
		wg.Go(func() { // concurrent readers on both workspaces
			for range 3 {
				if _, err := eng.Recall(ctx, "auth flows", "/ws/A", 5); err != nil {
					t.Errorf("recall A: %v", err)
				}
				if _, err := eng.Recall(ctx, "graphql", "/ws/B", 5); err != nil {
					t.Errorf("recall B: %v", err)
				}
				if _, err := eng.List(ctx, "/ws/B", "", 5, 0); err != nil {
					t.Errorf("list B: %v", err)
				}
			}
		})
	}
	wg.Wait()

	stA, err := eng.Stats(ctx, "/ws/A")
	if err != nil {
		t.Fatal(err)
	}
	stB, err := eng.Stats(ctx, "/ws/B")
	if err != nil {
		t.Fatal(err)
	}
	if stA.Total != 2*perWS || stA.Layers["L2_semantic"] != perWS || stA.Layers["L1_episodic"] != perWS {
		t.Fatalf("Stats(/ws/A) = %+v, want %d semantic + %d episodic", stA, perWS, perWS)
	}
	if stB.Total != perWS || stB.Layers["L2_semantic"] != perWS {
		t.Fatalf("Stats(/ws/B) = %+v, want %d semantic facts", stB, perWS)
	}
}

func newEngine(t *testing.T) *ladyM {
	t.Helper()
	eng, err := build(buildInput{
		EngineEnabled:    true,
		DBPath:           filepath.Join(t.TempDir(), "mem.db"),
		DefaultWorkspace: "/ws",
		Embedding:        "hashing",
		LLM:              "none",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = eng.Close() })
	return eng
}

// Given HOME pointed at a temp dir, When DefaultDBPath and ExpandHome run
// over tilde, bare-tilde, absolute, non-path-tilde, and empty inputs, Then
// the default path is $HOME/.woca/ladym.db, tildes expand under HOME,
// absolute paths pass through, "~notafile" stays literal, and empty stays
// empty.
func TestDefaultDBPathAndExpandHome(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if got := DefaultDBPath(); got != filepath.Join(home, ".woca", "ladym.db") {
		t.Fatalf("DefaultDBPath = %q", got)
	}
	if got := ExpandHome("~/x/y.db"); got != filepath.Join(home, "x", "y.db") {
		t.Fatalf("expand = %q", got)
	}
	if got := ExpandHome("~"); got != home {
		t.Fatalf("bare ~ = %q", got)
	}
	if got := ExpandHome("/abs/x.db"); got != "/abs/x.db" {
		t.Fatalf("absolute passthrough = %q", got)
	}
	if got := ExpandHome("~notafile"); got != "~notafile" {
		t.Fatalf("non-path tilde = %q", got)
	}
	if got := ExpandHome(""); got != "" {
		t.Fatalf("empty = %q", got)
	}
}

// Given build inputs missing, in turn, the enable flag, the db path, and
// the default workspace, When build runs, Then each input is rejected with
// an error.
func TestBuildValidation(t *testing.T) {
	if _, err := build(buildInput{}); err == nil {
		t.Fatal("disabled engine errors")
	}
	if _, err := build(buildInput{EngineEnabled: true}); err == nil {
		t.Fatal("missing db path errors")
	}
	if _, err := build(buildInput{EngineEnabled: true, DBPath: "/tmp/x.db"}); err == nil {
		t.Fatal("missing workspace errors")
	}
}

// Given a fresh embedded engine, When the full memory surface runs —
// remember, record event, recall, list, stats, forget by list id, plus
// IndexCode, SearchCode, and Consolidate — Then every call succeeds,
// recall and list return the stored fact, code indexing answers an
// informational report with empty search (the indexer is gone in LadyM
// v0.11.0), and consolidation without an LLM no-ops without error.
func TestEngineCRUDAndStats(t *testing.T) {
	eng := newEngine(t)
	ctx := t.Context()

	if eng.Description() == "" {
		t.Fatal("description empty")
	}
	if _, err := eng.Remember(ctx, "/ws", "the deploy script lives in scripts/", []string{"infra"}, "test"); err != nil {
		t.Fatal(err)
	}
	if err := eng.RecordEvent(ctx, "/ws", "agent-1", "ran tests", "3 passed", "success"); err != nil {
		t.Fatal(err)
	}

	hits, err := eng.Recall(ctx, "deploy script", "/ws", 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) == 0 {
		t.Fatal("recall found nothing")
	}

	list, err := eng.List(ctx, "/ws", "", 10, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) == 0 {
		t.Fatal("list empty")
	}

	if _, err := eng.Stats(ctx, "/ws"); err != nil {
		t.Fatal(err)
	}

	// Forget the first remembered entry via its list id.
	if len(list) > 0 {
		if err := eng.Forget(ctx, list[0].ID); err != nil {
			t.Fatal(err)
		}
	}

	// LadyM v0.11.0 removed the code indexer: the engine keeps the
	// memory.Engine contract with an informational no-op and empty code
	// search — code structure comes from SCV, not from LadyM.
	root := t.TempDir()
	if err := writeFile(root, "main.go", "package main\nfunc main() {}\n"); err != nil {
		t.Fatal(err)
	}
	if rep, err := eng.IndexCode(ctx, root, "/ws", true); err != nil || rep == "" {
		t.Fatalf("IndexCode = (%q, %v); want an informational report with no error", rep, err)
	}
	if hits, err := eng.SearchCode(ctx, "func main", "/ws", 5); err != nil || hits != nil {
		t.Fatalf("SearchCode = (%v, %v); want no hits and no error", hits, err)
	}

	// Consolidation without an LLM is a no-op message, not an error.
	if _, err := eng.Consolidate(ctx, "/ws", 0); err != nil {
		t.Fatal(err)
	}
}

func writeFile(root, name, content string) error {
	return os.WriteFile(filepath.Join(root, name), []byte(content), 0o644)
}

// Given a fresh embedded engine, When every default/fallback branch runs —
// zero topK and empty-workspace recall, layer-filtered and paged lists,
// default and explicit-workspace writes, forget of an unknown id, and
// empty-workspace index/consolidate — Then no call panics or errors.
func TestEngineBranches(t *testing.T) {
	eng := newEngine(t)
	ctx := t.Context()

	// Default topK and workspace fallback (empty workspace → default).
	if _, err := eng.Recall(ctx, "anything", "", 0); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.SearchCode(ctx, "anything", "", 0); err != nil {
		t.Fatal(err)
	}
	// Layer-filtered and paged lists.
	if _, err := eng.List(ctx, "", "semantic", 0, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.List(ctx, "", "", 5, 1); err != nil {
		t.Fatal(err)
	}
	// Writes with the default workspace (the withWorkspace no-swap path).
	if _, err := eng.Remember(ctx, "", "default workspace fact", nil, "t"); err != nil {
		t.Fatal(err)
	}
	// A different workspace takes the retarget path.
	if _, err := eng.Remember(ctx, "/other", "other workspace fact", nil, "t"); err != nil {
		t.Fatal(err)
	}
	if err := eng.RecordEvent(ctx, "/other", "a", "act", "obs", "out"); err != nil {
		t.Fatal(err)
	}

	// Forget with an unknown id is tolerated as a no-op or error depending
	// on the engine; both are acceptable as long as it does not panic.
	_ = eng.Forget(ctx, "no-such-id")

	if _, err := eng.Stats(ctx, "/other"); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.IndexCode(ctx, t.TempDir(), "/other", false); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.Consolidate(ctx, "/other", 0); err != nil {
		t.Fatal(err)
	}
	// Empty-workspace index/consolidate fallbacks.
	if _, err := eng.IndexCode(ctx, t.TempDir(), "", true); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.Consolidate(ctx, "", 0); err != nil {
		t.Fatal(err)
	}
}

// Given a built engine, When Close is called, Then it succeeds without
// error.
func TestEngineNilSafety(t *testing.T) {
	// Closing twice and after use stays safe.
	eng := newEngine(t)
	if err := eng.Close(); err != nil {
		t.Fatal(err)
	}
}

// Given HOME unset (empty), When DefaultDBPath runs, Then it returns an
// empty path.
func TestDefaultDBPathWithoutHome(t *testing.T) {
	t.Setenv("HOME", "")
	if got := DefaultDBPath(); got != "" {
		t.Fatalf("DefaultDBPath without HOME = %q, want empty", got)
	}
}

// Given a malformed URL containing a control character, When
// officialOpenAI checks it, Then it reports false.
func TestOfficialOpenAIRejectsMalformedURL(t *testing.T) {
	if officialOpenAI("http://exam\x7fle.com") {
		t.Fatal("malformed URL should not parse as official OpenAI")
	}
}

// Given a stale embedding-key env var and a build supplying a fresh key,
// When that build runs and is followed by a keyless build, Then the env
// var holds the fresh key after the first build and is unset after the
// second (a later keyless build must not inherit the stale value).
func TestBuildSetsEmbedKeyEnv(t *testing.T) {
	t.Setenv(embedKeyEnv, "stale-key")
	in := testInput(t)
	in.EmbeddingAPIKey = "fresh-key"
	eng, err := build(in)
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()
	if got := os.Getenv(embedKeyEnv); got != "fresh-key" {
		t.Fatalf("%s = %q, want fresh-key", embedKeyEnv, got)
	}
	// A later keyless build must not inherit the stale value.
	keyless := testInput(t)
	eng2, err := build(keyless)
	if err != nil {
		t.Fatal(err)
	}
	defer eng2.Close()
	if got := os.Getenv(embedKeyEnv); got != "" {
		t.Fatalf("%s = %q after keyless build, want unset", embedKeyEnv, got)
	}
}

// Given an inherit LLM with a stub chat model, When the engine builds and
// remembers, Then the build succeeds and the write lands.
func TestBuildInheritChatModel(t *testing.T) {
	in := testInput(t)
	in.LLM = "inherit"
	in.ChatModel = stubChatModel{}
	eng, err := build(in)
	if err != nil {
		t.Fatalf("build with inherit chat model: %v", err)
	}
	defer eng.Close()
	if _, err := eng.Remember(t.Context(), "/ws/test", "a fact stored via the inherited-model engine", nil, "t"); err != nil {
		t.Fatal(err)
	}
}

// Given a db path that sits under a regular file (so the database cannot
// open), When build runs, Then it returns an error instead of a broken
// engine.
func TestBuildEngineOpenFailure(t *testing.T) {
	blocker := filepath.Join(t.TempDir(), "blocker")
	if err := os.WriteFile(blocker, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	in := testInput(t)
	in.DBPath = filepath.Join(blocker, "mem.db")
	if _, err := build(in); err == nil {
		t.Fatal("build should fail when the engine cannot open its database")
	}
}

// TestEngineErrorsAfterClose: once the underlying store is closed every
// surface returns a wrapped error instead of panicking.
//
// Given a closed engine, When every memory surface is called afterwards,
// Then Recall, Remember, RecordEvent, List, Forget, Stats, and Consolidate
// return errors instead of panicking, SearchCode answers empty (the
// indexer is gone in LadyM v0.11.0), IndexCode still answers the
// informational report, and a second Close stays safe.
func TestEngineErrorsAfterClose(t *testing.T) {
	eng, err := build(testInput(t))
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Close(); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()

	if _, err := eng.Recall(ctx, "q", "/ws/test", 5); err == nil {
		t.Error("Recall after Close should fail")
	}
	// SearchCode no longer touches the engine (the indexer is gone in
	// LadyM v0.11.0), so it answers empty rather than failing.
	if hits, err := eng.SearchCode(ctx, "q", "/ws/test", 5); err != nil || hits != nil {
		t.Errorf("SearchCode after Close = (%v, %v); want no hits and no error", hits, err)
	}
	if _, err := eng.Remember(ctx, "/ws/test", "late fact", nil, "t"); err == nil {
		t.Error("Remember after Close should fail")
	}
	if err := eng.RecordEvent(ctx, "/ws/test", "a", "b", "c", "d"); err == nil {
		t.Error("RecordEvent after Close should fail")
	}
	if _, err := eng.List(ctx, "/ws/test", "", 10, 0); err == nil {
		t.Error("List after Close should fail")
	}
	if err := eng.Forget(ctx, "some-id"); err == nil {
		t.Error("Forget after Close should fail")
	}
	if _, err := eng.Stats(ctx, "/ws/test"); err == nil {
		t.Error("Stats after Close should fail")
	}
	root := t.TempDir()
	if err := writeFile(root, "main.go", "package main\nfunc main() {}\n"); err != nil {
		t.Fatal(err)
	}
	if rep, err := eng.IndexCode(ctx, root, "/ws/test", true); err != nil || rep == "" {
		t.Errorf("IndexCode after Close = (%q, %v); want the informational report", rep, err)
	}
	if _, err := eng.Consolidate(ctx, "/ws/test", 0); err == nil {
		t.Error("Consolidate after Close should fail")
	}
	_ = eng.Close() // second Close stays safe
}

// stubChatModel satisfies language.ChatModel for build(LLM=inherit); the
// adapter only stores the model, so no method is ever invoked.
type stubChatModel struct {
	language.ChatModel
}

// Given a built engine whose store has been closed, When every
// memory.Engine path is exercised (recall, remember, record event, list,
// forget, stats, consolidate), Then each returns an error instead of
// panicking — a deep error-injection sweep over the embedded adapter — and
// IndexCode still answers the informational report because it never
// touches the closed engine.
func TestLadyMEngineClosedSurfacesErrors(t *testing.T) {
	dir := t.TempDir()
	eng, err := build(buildInput{
		EngineEnabled: true, DBPath: filepath.Join(dir, "l.db"),
		DefaultWorkspace: "/w", Embedding: "hashing", LLM: "none",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Close(); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	check := func(what string, err error) {
		t.Helper()
		if err == nil {
			t.Fatalf("%s: no error after close", what)
		}
	}
	_, err = eng.Recall(ctx, "q", "/w", 3)
	check("recall", err)
	_, err = eng.Remember(ctx, "/w", "x", nil, "s")
	check("remember", err)
	check("recordevent", eng.RecordEvent(ctx, "/w", "a", "b", "c", "d"))
	_, err = eng.List(ctx, "/w", "", 5, 0)
	check("list", err)
	check("forget", eng.Forget(ctx, "id"))
	_, err = eng.Stats(ctx, "/w")
	check("stats", err)
	// IndexCode never touches the closed engine (the indexer is gone);
	// it must still answer the informational report without panicking.
	if rep, err := eng.IndexCode(ctx, dir, "/w", false); err != nil || rep == "" {
		t.Errorf("IndexCode after close = (%q, %v); want the informational report", rep, err)
	}
	_, err = eng.Consolidate(ctx, "/w", 0)
	check("consolidate", err)
}

// The retain pipeline's load-bearing path: auto-retain writes only L1
// episodes (the Q/A material rides the observation); the composed System 2
// cycle is what promotes that material into an L2 fact, and a repeated
// cycle must not duplicate it.
//
// Given an L1 episode whose observation carries Q/A material, When
// consolidation runs twice, Then the first cycle promotes the material
// into exactly one L2 fact (facts_promoted=1) and the second cycle skips
// the already-marked episode (facts_promoted=0) without duplicating the
// fact.
func TestConsolidatePromotesEpisodeMaterialIntoFacts(t *testing.T) {
	eng := newEngine(t)
	ctx := t.Context()

	if err := eng.RecordEvent(ctx, "/ws", "woca", "run",
		"Q: which framework does this project use?\nA: fiber, pinned in go.mod", "success"); err != nil {
		t.Fatal(err)
	}
	report, err := eng.Consolidate(ctx, "/ws", 0)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(report, "facts_promoted=1") {
		t.Fatalf("report = %q, want one promotion", report)
	}
	facts, err := eng.List(ctx, "/ws", "L2_semantic", 10, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(facts) != 1 || !strings.Contains(facts[0].Content, "which framework does this project use?") {
		t.Fatalf("facts = %+v", facts)
	}

	// A second cycle no-ops on the already-promoted episode: the
	// consolidated_at mark skips it in selection (facts_promoted=0), so the
	// fact layer stays at one entry without re-classifying anything.
	report2, err := eng.Consolidate(ctx, "/ws", 0)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(report2, "facts_promoted=0") {
		t.Fatalf("second report = %q, want no promotions", report2)
	}
	facts, err = eng.List(ctx, "/ws", "L2_semantic", 10, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(facts) != 1 {
		t.Fatalf("repeated cycle duplicated facts: %+v", facts)
	}
}

// Given two stored facts and edges inserted behind the engine's back — one
// valid, one pointing at a nonexistent memory (the legacy pre-FK shape) —
// When consolidation runs, Then the dangling edge is deleted and the valid
// edge survives.
func TestConsolidateSweepsDanglingEdges(t *testing.T) {
	eng := newEngine(t)
	ctx := t.Context()

	id1, err := eng.Remember(ctx, "", "fact one about auth flows", nil, "test")
	if err != nil || id1 == "" {
		t.Fatalf("Remember one: id=%q err=%v", id1, err)
	}
	id2, err := eng.Remember(ctx, "", "fact two about auth flows", nil, "test")
	if err != nil || id2 == "" {
		t.Fatalf("Remember two: id=%q err=%v", id2, err)
	}

	// Insert edges behind the engine's back: one valid, one pointing at a
	// memory that does not exist (the legacy pre-FK shape the sweep fixes).
	db, err := sql.Open("sqlite", eng.path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(
		`INSERT INTO edges (id, src_id, relation, dst_id, weight, valid_from)
		 VALUES ('e-ok', ?, 'relates_to', ?, 1.0, 0)`, id1, id2); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(
		`INSERT INTO edges (id, src_id, relation, dst_id, weight, valid_from)
		 VALUES ('e-dangling', ?, 'relates_to', 'memory-that-never-existed', 1.0, 0)`, id1); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.Consolidate(ctx, "", 0); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM edges WHERE id = 'e-dangling'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatal("Consolidate left the dangling edge behind")
	}
	if err := db.QueryRow(`SELECT COUNT(*) FROM edges WHERE id = 'e-ok'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatal("Consolidate removed the valid edge")
	}
}
