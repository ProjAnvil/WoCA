// serviceexec.go serves the process endpoints: exec (one-shot),
// start/output/input/kill (the interactive session family). The file
// endpoints live in servicefile.go; sandbox lifecycle in service.go.
package executor

import (
	"encoding/base64"
	"net/http"
	"strconv"
	"time"
)

func (s *Service) handleExec(sbx *sandbox, w http.ResponseWriter, r *http.Request) {
	var body struct {
		Argv      []string          `json:"argv"`
		Cwd       string            `json:"cwd"`
		Env       map[string]string `json:"env"`
		Stdin     string            `json:"stdin"`
		TimeoutMs int64             `json:"timeout_ms"`
	}
	if !decodeBody(w, r, &body) {
		return
	}
	if len(body.Argv) == 0 {
		writeErr(w, http.StatusBadRequest, "argv must not be empty")
		return
	}
	stdin, err := base64.StdEncoding.DecodeString(body.Stdin)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "stdin not base64")
		return
	}
	spec := ExecSpec{Cmd: body.Argv, Dir: body.Cwd, Env: envPairs(body.Env), Stdin: stdin}
	if body.TimeoutMs > 0 {
		// The backend kills the command at the deadline (design §10.2
		// exec timeout: kill the process, fail the run).
		spec.Timeout = time.Duration(body.TimeoutMs) * time.Millisecond
	}
	res, err := sbx.container.Exec(r.Context(), spec)
	if err != nil {
		s.log.Error().Err(err).Str("sandbox", sbx.id).Strs("argv", body.Argv).Msg("exec failed")
		writeErr(w, http.StatusInternalServerError, "exec: "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"exit_code": res.ExitCode,
		"stdout":    base64.StdEncoding.EncodeToString(res.Stdout),
		"stderr":    base64.StdEncoding.EncodeToString(res.Stderr),
	})
}

func (s *Service) handleStart(sbx *sandbox, w http.ResponseWriter, r *http.Request) {
	var body struct {
		Argv []string          `json:"argv"`
		Cwd  string            `json:"cwd"`
		Env  map[string]string `json:"env"`
	}
	if !decodeBody(w, r, &body) {
		return
	}
	if len(body.Argv) == 0 {
		writeErr(w, http.StatusBadRequest, "argv must not be empty")
		return
	}
	// The process outlives the request: it runs under the service's
	// lifetime context (canceled by Close), never the request's.
	proc, err := sbx.container.Start(s.ctx, ExecSpec{Cmd: body.Argv, Dir: body.Cwd, Env: envPairs(body.Env)})
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "start: "+err.Error())
		return
	}
	sid, ses := sbx.addSession(proc)
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		ses.pump(s.ctx)
	}()
	writeJSON(w, http.StatusOK, map[string]string{"session_id": sid})
}

func (s *Service) handleOutput(_ *sandbox, ses *procSession, w http.ResponseWriter, r *http.Request) {
	offset := 0
	if v := r.URL.Query().Get("offset"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil {
			writeErr(w, http.StatusBadRequest, "bad offset "+strconv.Quote(v))
			return
		}
		if n > 0 {
			offset = n
		}
	}
	ses.touch()
	events, next, done, exit := ses.snapshot(offset)
	type event struct {
		Stream string `json:"stream"`
		Data   string `json:"data"`
	}
	out := struct {
		Events     []event `json:"events"`
		Done       bool    `json:"done"`
		ExitCode   int     `json:"exit_code"`
		NextOffset int     `json:"next_offset"`
	}{
		Events:     make([]event, 0, len(events)),
		Done:       done,
		ExitCode:   exit,
		NextOffset: next,
	}
	for _, e := range events {
		out.Events = append(out.Events, event{Stream: e.Stream, Data: base64.StdEncoding.EncodeToString(e.Data)})
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Service) handleInput(_ *sandbox, ses *procSession, w http.ResponseWriter, r *http.Request) {
	var body struct {
		Data string `json:"data"`
		EOF  bool   `json:"eof"`
	}
	if !decodeBody(w, r, &body) {
		return
	}
	ses.touch()
	if body.EOF {
		if err := ses.proc.CloseStdin(); err != nil && !ses.isDone() {
			writeErr(w, http.StatusInternalServerError, "stdin close: "+err.Error())
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	data, err := base64.StdEncoding.DecodeString(body.Data)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "input data not base64")
		return
	}
	if ses.isDone() {
		w.WriteHeader(http.StatusNoContent) // no-op after exit per §3.5
		return
	}
	if err := ses.proc.WriteStdin(data); err != nil {
		if ses.isDone() {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		writeErr(w, http.StatusInternalServerError, "stdin write: "+err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Service) handleKill(_ *sandbox, ses *procSession, w http.ResponseWriter, r *http.Request) {
	ses.touch()
	if err := ses.proc.Kill(r.Context()); err != nil && !ses.isDone() {
		writeErr(w, http.StatusInternalServerError, "kill: "+err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent) // killing an exited session is a no-op per §3.6
}
