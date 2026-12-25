package server

// Session queue API tests: the snapshot/reorder/remove surface over the
// agent's mid-turn queue, scoped per session. The queue is armed directly
// through the agent (QueueInputFor — the same seam POST /api/runs/{id}/input
// queues through), so every scenario stays synchronous; the HTTP surface is
// what the assertions read. The 409 contract is the point: a stale id set
// answers "queue changed, refresh", never a guessed mapping.

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/rs/zerolog"
)

// newQueueAPIServer serves a queue-API test server. No model traffic is
// needed — the queue surface never invokes the model — so the agent comes
// unarmed and the scenarios arm its queue directly through s.agent.
func newQueueAPIServer(t *testing.T) (*Server, *httptest.Server) {
	t.Helper()
	s := New(Config{
		Agent:      newWakeAgent(t, 0),
		Static:     fstest.MapFS{},
		Logger:     zerolog.Nop(),
		SessionDir: t.TempDir(),
		WorkDir:    t.TempDir(),
	})
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)
	return s, ts
}

// queueDo issues one queue-API request and returns status + body.
func queueDo(t *testing.T, method, url, body string) (int, []byte) {
	t.Helper()
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, url, rd)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	out, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, out
}

// getQueueSnapshot fetches and decodes one session's queue snapshot.
func getQueueSnapshot(t *testing.T, ts *httptest.Server, sid string) []queueItem {
	t.Helper()
	status, body := queueDo(t, http.MethodGet, ts.URL+"/api/sessions/"+sid+"/queue", "")
	if status != http.StatusOK {
		t.Fatalf("GET queue %s = %d %s", sid, status, body)
	}
	var items []queueItem
	if err := json.Unmarshal(body, &items); err != nil {
		t.Fatalf("bad snapshot %q: %v", body, err)
	}
	return items
}

// postQueueReorder posts the reorder body over sid's ids.
func postQueueReorder(t *testing.T, ts *httptest.Server, sid string, ids []uint64) (int, []byte) {
	t.Helper()
	body, err := json.Marshal(map[string]any{"ids": ids})
	if err != nil {
		t.Fatal(err)
	}
	return queueDo(t, http.MethodPost, ts.URL+"/api/sessions/"+sid+"/queue/reorder", string(body))
}

// queueTexts renders a snapshot's texts in order, for one-line failure
// messages.
func queueTexts(items []queueItem) []string {
	out := make([]string, len(items))
	for i, it := range items {
		out[i] = it.Text
	}
	return out
}

// Given a session with nothing queued and one holding two steers,
// When both queues are fetched,
// Then the empty queue renders [] (never null) and the queued one carries
// {id, text} objects in delivery order, the ids the reorder/remove actions
// address.
func TestSessionQueueSnapshotShape(t *testing.T) {
	s, ts := newQueueAPIServer(t)

	status, body := queueDo(t, http.MethodGet, ts.URL+"/api/sessions/sess-q-empty/queue", "")
	if status != http.StatusOK {
		t.Fatalf("GET empty queue = %d %s", status, body)
	}
	if strings.TrimSpace(string(body)) != "[]" {
		t.Fatalf("empty queue body = %q, want []", body)
	}

	s.agent.QueueInputFor("sess-q-a", "first steer")
	s.agent.QueueInputFor("sess-q-a", "second steer")
	items := getQueueSnapshot(t, ts, "sess-q-a")
	if len(items) != 2 ||
		items[0].ID == 0 || items[0].Text != "first steer" ||
		items[1].ID == 0 || items[1].Text != "second steer" || items[1].ID == items[0].ID {
		t.Fatalf("snapshot = %+v, want two {id,text} objects in delivery order", items)
	}
}

// Given a session holding three queued steers,
// When they are reordered over HTTP and the snapshot is re-fetched,
// Then the reorder's answer IS the fresh snapshot (the requested order),
// the GET agrees, and a reorder naming a stranger id or an empty set over
// the visible items answers 409 S-B-0202 (refresh; the server never
// guesses) with the order untouched.
func TestSessionQueueReorderReachesTheQueue(t *testing.T) {
	s, ts := newQueueAPIServer(t)
	const sid = "sess-q-reorder"
	for _, text := range []string{"one", "two", "three"} {
		s.agent.QueueInputFor(sid, text)
	}
	items := getQueueSnapshot(t, ts, sid)
	if len(items) != 3 {
		t.Fatalf("baseline snapshot = %+v, want three items", items)
	}

	status, body := postQueueReorder(t, ts, sid, []uint64{items[2].ID, items[0].ID, items[1].ID})
	if status != http.StatusOK {
		t.Fatalf("reorder = %d %s", status, body)
	}
	var reordered []queueItem
	if err := json.Unmarshal(body, &reordered); err != nil {
		t.Fatalf("bad reorder answer %q: %v", body, err)
	}
	if got := queueTexts(reordered); strings.Join(got, ",") != "three,one,two" {
		t.Fatalf("reorder answer = %v, want the fresh snapshot three,one,two", got)
	}
	if got := queueTexts(getQueueSnapshot(t, ts, sid)); strings.Join(got, ",") != "three,one,two" {
		t.Fatalf("snapshot after reorder = %v", got)
	}

	// A stranger id or an empty set over the visible items: 409 with the
	// stable code, and the queue keeps the last good order.
	cases := []struct {
		name string
		ids  []uint64
	}{
		{"stranger id", []uint64{items[0].ID + 1000, items[1].ID, items[2].ID}},
		{"empty set over visible items", []uint64{}},
	}
	for _, tc := range cases {
		status, body := postQueueReorder(t, ts, sid, tc.ids)
		if status != http.StatusConflict {
			t.Errorf("%s: reorder = %d %s, want 409", tc.name, status, body)
			continue
		}
		wantCode(t, body, "S-B-0202")
		if got := queueTexts(getQueueSnapshot(t, ts, sid)); strings.Join(got, ",") != "three,one,two" {
			t.Errorf("%s: mismatch rearranged the queue: %v", tc.name, got)
		}
	}
}

// Given a session holding two queued steers,
// When one is removed by id over HTTP, the same id is removed again, a
// malformed id is removed, and a reorder built from the stale pre-remove
// ids is posted,
// Then the removal answers with the fresh snapshot, the repeat and the
// malformed id answer 404 S-B-0004 and 400 S-B-0100, and the stale reorder
// answers 409 S-B-0202 — the delete raced the client's view, so it
// refreshes.
func TestSessionQueueRemoveAndStaleReorder(t *testing.T) {
	s, ts := newQueueAPIServer(t)
	const sid = "sess-q-remove"
	s.agent.QueueInputFor(sid, "first steer")
	s.agent.QueueInputFor(sid, "second steer")
	items := getQueueSnapshot(t, ts, sid)
	if len(items) != 2 {
		t.Fatalf("baseline snapshot = %+v, want two items", items)
	}
	staleIDs := []uint64{items[0].ID, items[1].ID}

	status, body := queueDo(t, http.MethodDelete,
		ts.URL+"/api/sessions/"+sid+"/queue/"+strconv.FormatUint(items[0].ID, 10), "")
	if status != http.StatusOK {
		t.Fatalf("remove = %d %s", status, body)
	}
	var after []queueItem
	if err := json.Unmarshal(body, &after); err != nil {
		t.Fatalf("bad remove answer %q: %v", body, err)
	}
	if got := queueTexts(after); strings.Join(got, ",") != "second steer" {
		t.Fatalf("remove answer = %v, want the fresh snapshot with only the second steer", got)
	}

	// The id is gone: a repeat delete is 404, a malformed id is 400.
	status, body = queueDo(t, http.MethodDelete,
		ts.URL+"/api/sessions/"+sid+"/queue/"+strconv.FormatUint(items[0].ID, 10), "")
	if status != http.StatusNotFound {
		t.Fatalf("repeat remove = %d %s, want 404", status, body)
	}
	wantCode(t, body, "S-B-0004")
	status, body = queueDo(t, http.MethodDelete,
		ts.URL+"/api/sessions/"+sid+"/queue/not-a-number", "")
	if status != http.StatusBadRequest {
		t.Fatalf("malformed remove = %d %s, want 400", status, body)
	}
	wantCode(t, body, "S-B-0100")

	// A reorder from the pre-delete view is stale now: 409, refresh.
	status, body = postQueueReorder(t, ts, sid, staleIDs)
	if status != http.StatusConflict {
		t.Fatalf("stale reorder after remove = %d %s, want 409", status, body)
	}
	wantCode(t, body, "S-B-0202")
	if got := queueTexts(getQueueSnapshot(t, ts, sid)); strings.Join(got, ",") != "second steer" {
		t.Fatalf("stale reorder must not rearrange: %v", got)
	}
}

// Given two sessions holding one item each,
// When session A's queue endpoints are pointed at session B's item id,
// Then A's snapshot never lists B's item, A's reorder naming it answers 409,
// A's delete of it answers 404, and B's queue survives it all intact.
func TestSessionQueueSessionIsolation(t *testing.T) {
	s, ts := newQueueAPIServer(t)
	s.agent.QueueInputFor("sess-a", "a item")
	s.agent.QueueInputFor("sess-b", "b item")

	itemsA := getQueueSnapshot(t, ts, "sess-a")
	itemsB := getQueueSnapshot(t, ts, "sess-b")
	if len(itemsA) != 1 || itemsA[0].Text != "a item" {
		t.Fatalf("snapshot for a = %+v, want only a's item", itemsA)
	}
	if len(itemsB) != 1 || itemsB[0].Text != "b item" {
		t.Fatalf("snapshot for b = %+v, want only b's item", itemsB)
	}

	// A's reorder naming b's id: b's item is invisible to a, so the set is
	// wrong — 409, refresh.
	status, body := postQueueReorder(t, ts, "sess-a", []uint64{itemsA[0].ID, itemsB[0].ID})
	if status != http.StatusConflict {
		t.Fatalf("reorder mixing b's id = %d %s, want 409", status, body)
	}
	wantCode(t, body, "S-B-0202")

	// A's delete of b's id: indistinguishable from an unknown id — 404.
	status, body = queueDo(t, http.MethodDelete,
		ts.URL+"/api/sessions/sess-a/queue/"+strconv.FormatUint(itemsB[0].ID, 10), "")
	if status != http.StatusNotFound {
		t.Fatalf("foreign delete = %d %s, want 404", status, body)
	}
	wantCode(t, body, "S-B-0004")

	// B's queue survived A's attempts untouched.
	if got := queueTexts(getQueueSnapshot(t, ts, "sess-b")); strings.Join(got, ",") != "b item" {
		t.Fatalf("b's queue after a's attempts = %v", got)
	}
}

// Given a server with no agent wired,
// When any session-queue endpoint is hit,
// Then every one of the three answers 503 — they all dereference the
// agent before touching the queue.
func TestSessionQueueWithoutAgentAnswersUnavailable(t *testing.T) {
	s := New(Config{
		Static:     fstest.MapFS{},
		Logger:     zerolog.Nop(),
		SessionDir: t.TempDir(),
		WorkDir:    t.TempDir(),
	})
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)

	for _, tc := range []struct{ name, method, path string }{
		{"snapshot", http.MethodGet, "/api/sessions/sess/queue"},
		{"reorder", http.MethodPost, "/api/sessions/sess/queue/reorder"},
		{"remove", http.MethodDelete, "/api/sessions/sess/queue/1"},
	} {
		status, body := queueDo(t, tc.method, ts.URL+tc.path, "{}")
		if status != http.StatusServiceUnavailable {
			t.Errorf("%s without agent = %d %s, want 503", tc.name, status, body)
		}
	}
}

// Given a queued item and a reorder body the decoder rejects — plain
// garbage, or ids of the wrong type,
// When the reorder is posted,
// Then the answer is 400 and the queue is untouched.
func TestSessionQueueReorderRejectsMalformedBody(t *testing.T) {
	s, ts := newQueueAPIServer(t)
	s.agent.QueueInputFor("sess-malformed", "m item")

	for _, tc := range []struct{ name, body string }{
		{"not json", "not json"},
		{"ids of the wrong type", `{"ids": "1"}`},
	} {
		status, body := queueDo(t, http.MethodPost,
			ts.URL+"/api/sessions/sess-malformed/queue/reorder", tc.body)
		if status != http.StatusBadRequest {
			t.Errorf("%s reorder = %d %s, want 400", tc.name, status, body)
		}
	}
	if got := queueTexts(getQueueSnapshot(t, ts, "sess-malformed")); strings.Join(got, ",") != "m item" {
		t.Fatalf("queue after malformed reorders = %v, want untouched", got)
	}
}
