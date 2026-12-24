// backgroundshell.go is the backgroundShell type's own machinery: the
// line-buffered output capture (bounded, with truncation markers), the
// status snapshots and the completion text. The registry driving shells
// lives in background.go; the model-facing tools in backgroundtools.go.
package tools

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

// lineWriter appends to a background shell's buffer under its lock.
type lineWriter struct{ sh *backgroundShell }

func (w lineWriter) Write(p []byte) (int, error) {
	w.sh.mu.Lock()
	defer w.sh.mu.Unlock()
	w.sh.appendLocked(p)
	return len(p), nil
}

// appendLocked appends output bytes and enforces the keep-tail cap (F3):
// once the buffer passes MaxBufferedOutputBytes the overflow is dropped from
// the front and counted, and the cut is backed off to a UTF-8 rune boundary
// so a multibyte character is never split. Reslicing keeps this amortized
// O(1) per byte — the underlying array is only recopied when append grows
// it, roughly once per cap's worth of throughput.
func (sh *backgroundShell) appendLocked(p []byte) {
	sh.buf = append(sh.buf, p...)
	if overflow := len(sh.buf) - MaxBufferedOutputBytes; overflow > 0 {
		sh.buf = sh.buf[overflow:]
		sh.dropped += overflow
		for len(sh.buf) > 0 && !utf8.RuneStart(sh.buf[0]) {
			sh.buf = sh.buf[1:]
			sh.dropped++
		}
	}
}

// truncationMarker renders the loud dropped-bytes prefix (F3): one line,
// prepended once per read — not per poll batch — naming exactly how many
// older bytes the cap discarded.
func truncationMarker(dropped int) string {
	return fmt.Sprintf("[%d older bytes truncated]\n", dropped)
}

// outputLocked renders the shell's output for readers: the kept tail plus,
// when the cap dropped bytes, the truncation marker in front. The caller
// holds sh.mu.
func (sh *backgroundShell) outputLocked() string {
	if sh.dropped == 0 {
		return string(sh.buf)
	}
	return truncationMarker(sh.dropped) + string(sh.buf)
}

// snapshot renders the shell's current state (never races with the writer
// goroutine).
func (sh *backgroundShell) snapshot() BackgroundShellStatus {
	sh.mu.Lock()
	defer sh.mu.Unlock()
	return sh.snapshotLocked()
}

// snapshotLocked is snapshot for callers already holding sh.mu.
func (sh *backgroundShell) snapshotLocked() BackgroundShellStatus {
	st := BackgroundShellStatus{
		ID:        sh.id,
		Session:   sh.session,
		Command:   sh.command,
		Owner:     sh.owner,
		Running:   true,
		ExitCode:  -1,
		Killed:    sh.killed,
		StoppedBy: sh.stoppedBy,
		StartedAt: sh.started,
		// The honest total produced so far, dropped prefix included — the
		// kept buffer alone would under-report a capped shell (F3).
		OutputBytes: sh.dropped + len(sh.buf),
	}
	select {
	case <-sh.done:
		st.Running = false
		st.ExitCode = sh.exit
		st.EndedAt = sh.ended
	default:
	}
	return st
}

// completion renders the completion body handed to the notify callback and
// reports who killed the shell ("" for a natural exit). The first line is
// stop-attributed (PM §4.6): a user kill says who did it, a model kill names
// the tool, a natural exit keeps the exit-code line. The body carries no
// wrapper tags — the queue tag the agent wraps around this text is the
// single <background-task-completed> wrapper the model sees.
func (sh *backgroundShell) completion() (text string, stoppedBy StopOrigin) {
	sh.mu.Lock()
	st := BackgroundShellStatus{ID: sh.id, Command: sh.command, ExitCode: sh.exit, StoppedBy: sh.stoppedBy}
	out := string(sh.buf)
	dropped := sh.dropped
	sh.mu.Unlock()
	var b strings.Builder
	switch st.StoppedBy {
	case StopByUser:
		fmt.Fprintf(&b, "Background shell %s was killed by the user: %s\n", st.ID, st.Command)
	case StopByModel:
		fmt.Fprintf(&b, "Background shell %s was killed (KillShell): %s\n", st.ID, st.Command)
	default:
		fmt.Fprintf(&b, "Background shell %s finished (exit code %d): %s\n", st.ID, st.ExitCode, st.Command)
	}
	if out != "" {
		if len(out) > NotificationOutputCap {
			out = "…\n" + out[len(out)-NotificationOutputCap:]
		}
		// The buffer cap's dropped prefix leads the tail (F3): the
		// notification must never silently lose the older bytes the
		// 1 MiB cap discarded. The notification clamp above is
		// independent and stays as-is.
		if dropped > 0 {
			out = truncationMarker(dropped) + out
		}
		fmt.Fprintf(&b, "Output (tail):\n%s\n", strings.TrimRight(out, "\n"))
	}
	return b.String(), st.StoppedBy
}
