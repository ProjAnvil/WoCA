package agent

import "testing"

// Given a task list,
// When Create, Get, Update, and List run — including an update on a missing
// id —
// Then creation starts pending with an id, get and partial update
// round-trip, the list reflects the record, and the missing-id update is
// not ok.
func TestTaskListCRUD(t *testing.T) {
	l := newTaskList()

	rec := l.Create("subject", "desc", "doing")
	if rec.ID == "" || rec.Status != TaskRecordPending {
		t.Fatalf("created = %+v", rec)
	}

	got, ok := l.Get(rec.ID)
	if !ok || got.Subject != "subject" {
		t.Fatalf("get = %+v ok=%v", got, ok)
	}

	upd, ok := l.Update(rec.ID, TaskRecordInProgress, "", "new desc")
	if !ok || upd.Status != TaskRecordInProgress || upd.Description != "new desc" {
		t.Fatalf("update = %+v ok=%v", upd, ok)
	}

	if got := len(l.List()); got != 1 {
		t.Fatalf("list len = %d", got)
	}

	if _, ok := l.Update("nope", TaskRecordCompleted, "", ""); ok {
		t.Fatal("Update on missing id should not be ok")
	}
}
