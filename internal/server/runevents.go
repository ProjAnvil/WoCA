// runevents.go is the Run type's event plane: seq-stamped emission, the
// bounded subscriber fanout (SSE readers) and the dropped-event counter
// /api/stats reports.

package server

// emit appends an event to history and fans it out to live subscribers.
func (r *Run) emit(ev Event) {
	r.mu.Lock()
	ev = r.appendEvent(ev)
	r.mu.Unlock()
	if r.mirror != nil {
		r.mirror(ev)
	}
}

// appendEvent is emit's locked body — seq assignment, history append and
// subscriber fanout — returning the seq-stamped event (the mirror persists
// that copy). Callers hold r.mu; answer() uses it directly so the
// interrupt_resolved emission shares ONE critical section with the done
// re-check, which is what keeps a resolution from ordering past the
// terminal event when an answer races finish().
func (r *Run) appendEvent(ev Event) Event {
	r.seq++
	ev.Seq = r.seq
	r.history = append(r.history, ev)
	for sub := range r.subs {
		select {
		case sub.ch <- ev:
		default:
			r.dropped.Add(1) // dropped events on slow consumers are observable (/api/stats)
		}
	}
	return ev
}

func (r *Run) droppedCount() int64 { return r.dropped.Load() }

// subscribe registers a new SSE connection, replaying prior history first.
func (r *Run) subscribe() *subscriber {
	r.mu.Lock()
	sub := &subscriber{ch: make(chan Event, len(r.history)+64)}
	for _, ev := range r.history {
		sub.ch <- ev
	}
	r.subs[sub] = struct{}{}
	r.mu.Unlock()
	return sub
}

// subscribeSince replays only events after lastSeq, then goes live. gap is
// true when lastSeq points before the oldest retained event (the replay
// window can't cover it — the client should refetch a full snapshot).
func (r *Run) subscribeSince(lastSeq int64) (*subscriber, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	sub := &subscriber{ch: make(chan Event, len(r.history)+64)}
	gap := false
	if lastSeq > 0 && len(r.history) > 0 && r.history[0].Seq > lastSeq+1 {
		gap = true
	}
	for _, ev := range r.history {
		if ev.Seq > lastSeq {
			sub.ch <- ev
		}
	}
	r.subs[sub] = struct{}{}
	return sub, gap
}

// unsubscribe removes a closed SSE connection.
func (r *Run) unsubscribe(sub *subscriber) {
	r.mu.Lock()
	delete(r.subs, sub)
	r.mu.Unlock()
}
