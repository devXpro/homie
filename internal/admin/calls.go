package admin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/jsonschema-go/jsonschema"

	"github.com/devXpro/homie/internal/audit"
	"github.com/devXpro/homie/internal/hub"
	"github.com/devXpro/homie/internal/plugins"
	"github.com/devXpro/homie/internal/wire"
)

// Admin tool calls (ADMIN-API §3.5, "Tool call rules"): validated against the input schema, detached from the HTTP
// request, one running call per tool, progress over SSE, finished calls kept for 15 minutes (at most 100).

const (
	keepCalls    = 100
	keepCallsFor = 15 * time.Minute
)

type progressJSON struct {
	Progress float64 `json:"progress"`
	Total    float64 `json:"total,omitempty"`
	Message  string  `json:"message,omitempty"`
	// MessageI18n holds Message translated by language ({"ru": "…"}); an addition to ADMIN-API §2 (orchestrator,
	// 2026-11-15). The SPA picks its language and falls back to Message.
	MessageI18n map[string]string `json:"messageI18n,omitempty"`
}

type callResultJSON struct {
	Text       string          `json:"text"`
	Structured json.RawMessage `json:"structured,omitempty"`
}

type callErrorJSON struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

type callJSON struct {
	ID         string          `json:"id"`
	Tool       string          `json:"tool"`
	PluginID   string          `json:"pluginId"`
	Title      string          `json:"title"`
	Args       json.RawMessage `json:"args"`
	State      string          `json:"state"`
	StartedAt  string          `json:"startedAt"`
	EndedAt    *string         `json:"endedAt,omitempty"`
	DurationMs *int64          `json:"durationMs,omitempty"`
	TimeoutMs  int64           `json:"timeoutMs"`
	Progress   *progressJSON   `json:"progress,omitempty"`
	Input      *inputJSON      `json:"input,omitempty"`
	Result     *callResultJSON `json:"result,omitempty"`
	Error      *callErrorJSON  `json:"error,omitempty"`
}

// inputJSON is the question a running call waits on (ADMIN-API §2, Call.input); a new question has a new id.
type inputJSON struct {
	ID      string                          `json:"id"`
	Message string                          `json:"message"`
	Schema  json.RawMessage                 `json:"schema"`
	I18n    map[string]plugins.QuestionText `json:"i18n,omitempty"`
}

// callEntry is one call; c and waiting are guarded by Server.mu.
type callEntry struct {
	c         callJSON
	person    string // who started it from the admin (a person id); "" on the admin socket
	started   time.Time
	ended     time.Time
	cancel    context.CancelFunc
	cancelled bool
	// dismissed: the person closed the tool's question, so a call that then fails ends as cancelled
	dismissed bool
	// unanswered: the call ended while its question was open, so a timeout is the person's, not the device's
	unanswered bool
	done       chan struct{}

	asking  sync.Mutex // one question at a time
	waiting *waitingQuestion

	// SSE throttle for progress events
	lastSent time.Time
	pending  bool
}

// waitingQuestion is the question a call shows until its answer arrives.
type waitingQuestion struct {
	id     string
	schema *jsonschema.Schema
	form   *jsonschema.Resolved
	answer chan plugins.Answer // buffered: the answer handler never blocks
}

func (s *Server) startCall(q *request) error {
	var body struct {
		Args json.RawMessage `json:"args"`
	}
	if err := decode(q, &body); err != nil {
		return err
	}
	e, err := s.beginCall(q, q.r.PathValue("name"), body.Args)
	if err != nil {
		return err
	}
	if q.r.URL.Query().Get("wait") != "1" {
		return s.writeJSON(q, http.StatusAccepted, s.callSnapshot(e))
	}
	select {
	case <-e.done:
		return s.writeJSON(q, http.StatusOK, s.callSnapshot(e))
	case <-q.ctx.Done():
		return nil
	}
}

// beginCall starts a call of tool name with args (nil is {}) for the caller of q, detached from q: the checks, then
// the call on its own goroutine. The admin socket's `tool call` waits for it like ?wait=1.
func (s *Server) beginCall(q *request, name string, args json.RawMessage) (*callEntry, error) {
	if len(args) == 0 || string(args) == "null" {
		args = json.RawMessage(`{}`)
	}
	if len(args) > maxArgsBytes {
		return nil, errorf(http.StatusRequestEntityTooLarge, "too_large", "the tool arguments are too large")
	}
	tool, ok := s.findTool(name)
	if !ok {
		return nil, errorf(http.StatusNotFound, "unknown_tool", "no such tool")
	}
	if fields := s.validateArgs(tool, args); len(fields) > 0 {
		return nil, &wire.Error{
			Status: http.StatusBadRequest, Code: "invalid_args",
			Message: strings.TrimPrefix(fields[0].Path, "/") + ": " + fields[0].Message, Fields: fields,
		}
	}
	if !s.pluginUp(tool.PluginID) {
		return nil, errorf(http.StatusServiceUnavailable, "plugin_unavailable", "the plugin is not running")
	}
	caller := s.caller(q)

	s.mu.Lock()
	if id, busy := s.running[name]; busy {
		s.mu.Unlock()
		return nil, &wire.Error{Status: http.StatusConflict, Code: "call_running", Message: "this tool is already running",
			Extra: map[string]string{"callId": id}}
	}
	ctx, cancel := context.WithCancel(s.ctx)
	start := s.now()
	e := &callEntry{
		c: callJSON{
			ID: "c_" + randomID(9), Tool: name, PluginID: tool.PluginID, Title: tool.Title, Args: audit.Redact(args),
			State: "running", StartedAt: ts(start), TimeoutMs: tool.Timeout.Milliseconds(),
		},
		person:  caller.PersonID,
		started: start,
		cancel:  cancel,
		done:    make(chan struct{}),
	}
	if e.c.Title == "" {
		e.c.Title = name
	}
	s.calls[e.c.ID] = e
	s.running[name] = e.c.ID
	s.pruneCallsLocked()
	snapshot := e.c
	s.mu.Unlock()
	s.publishCall(snapshot)

	ctx = s.opts.WithProgress(ctx, func(p plugins.Progress) { s.callProgress(e, p) })
	// Only the admin can show a tool's questions; on the admin socket a question fails the call (needs_admin).
	if !q.local {
		ctx = s.opts.WithQuestions(ctx, func(ctx context.Context, qn plugins.Question) (plugins.Answer, error) {
			return s.ask(ctx, e, qn)
		})
	}
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer cancel()
		res, err := s.invoke(ctx, caller, tool, args)
		s.finishCall(e, res, err)
	}()
	return e, nil
}

func (s *Server) findTool(name string) (hub.Tool, bool) {
	for _, t := range s.host.Tools(hub.AudienceAdmin) {
		if t.Name == name {
			return t, true
		}
	}
	return hub.Tool{}, false
}

// pluginUp reports whether the host says the plugin runs; unknown plugins count as up and fail in Call.
func (s *Server) pluginUp(id string) bool {
	for _, st := range s.host.Status() {
		if st.ID == id {
			return st.State == hub.PluginUp
		}
	}
	return true
}

// invoke calls a tool with its own timeout and audits it, like the gateway does for assistants.
func (s *Server) invoke(ctx context.Context, caller hub.Caller, tool hub.Tool, args json.RawMessage) (hub.Result, error) {
	start := s.now()
	if tool.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, tool.Timeout)
		defer cancel()
	}
	res, err := s.host.Call(ctx, caller, tool.Name, args)
	if err != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) && !errors.Is(err, context.DeadlineExceeded) {
		err = errors.Join(err, context.DeadlineExceeded)
	}
	if s.opts.Activity != nil {
		e := hub.AuditEntry{
			At: start, Caller: caller, Tool: tool.Name, Args: audit.Redact(args),
			OK: err == nil && !res.IsError, Duration: s.now().Sub(start),
		}
		// The audit gets the gateway's text: a plugin's validation error quotes the rejected values, which may be
		// the secrets Redact hid in the arguments (the caller still sees the full message in the Call).
		switch {
		case errors.Is(err, context.Canceled):
			e.Error = "cancelled"
		case err == nil && res.IsError && res.Text == "":
			e.Error = failureText(res)
		default:
			e.Error = audit.ErrorText(res, err)
		}
		s.opts.Activity.Record(context.WithoutCancel(ctx), e)
	}
	return res, err
}

func (s *Server) finishCall(e *callEntry, res hub.Result, err error) {
	s.mu.Lock()
	end := s.now()
	e.ended = end
	e.c.EndedAt = optTS(end)
	d := end.Sub(e.started).Milliseconds()
	e.c.DurationMs = &d
	e.c.Input, e.waiting = nil, nil
	switch {
	case e.cancelled && err != nil, e.dismissed && (err != nil || res.IsError):
		e.c.State = "cancelled"
	case err == nil && res.IsError:
		e.c.State = "failed"
		e.c.Result = &callResultJSON{Text: failureText(res)}
	case err == nil:
		e.c.State = "ok"
		e.c.Result = &callResultJSON{Text: res.Text}
		if len(res.Structured) > 0 && json.Valid(res.Structured) {
			e.c.Result.Structured = res.Structured
		}
	default:
		e.c.State = "error"
		e.c.Error = callError(err, e.c.TimeoutMs)
		if e.unanswered && errors.Is(err, context.DeadlineExceeded) {
			e.c.Error = &callErrorJSON{Code: "no_answer", Message: fmt.Sprintf("the question was not answered within %d s", e.c.TimeoutMs/1000)}
		}
	}
	if s.running[e.c.Tool] == e.c.ID {
		delete(s.running, e.c.Tool)
	}
	e.pending = false
	snapshot := e.c
	s.mu.Unlock()
	close(e.done)
	s.publishCall(snapshot)
}

func callError(err error, timeoutMs int64) *callErrorJSON {
	switch {
	case errors.Is(err, hub.ErrPluginDown):
		return &callErrorJSON{Code: "plugin_unavailable", Message: "the plugin stopped during the call"}
	case errors.Is(err, context.DeadlineExceeded):
		return &callErrorJSON{Code: "timeout", Message: fmt.Sprintf("the tool did not answer within %d s", timeoutMs/1000)}
	case errors.Is(err, hub.ErrUnknownTool):
		return &callErrorJSON{Code: "unknown_tool", Message: "the tool is gone"}
	case errors.Is(err, hub.ErrNoOneToAsk):
		return &callErrorJSON{Code: "needs_admin", Message: "the tool asks a question, which only the Homie admin can show: run it there"}
	default:
		return &callErrorJSON{Code: "internal", Message: err.Error()}
	}
}

// ask shows a tool's question in its call and waits for the answer of the person who started the call (POST
// /calls/{id}/input), for the end of the call, or for its timeout. A call shows one question at a time.
func (s *Server) ask(ctx context.Context, e *callEntry, qn plugins.Question) (plugins.Answer, error) {
	e.asking.Lock()
	defer e.asking.Unlock()
	var schema jsonschema.Schema
	if err := json.Unmarshal(qn.Schema, &schema); err != nil {
		return plugins.Answer{}, fmt.Errorf("the question's form: %w", err)
	}
	form, err := schema.Resolve(nil)
	if err != nil {
		return plugins.Answer{}, fmt.Errorf("the question's form: %w", err)
	}
	w := &waitingQuestion{id: "q_" + randomID(9), schema: &schema, form: form, answer: make(chan plugins.Answer, 1)}
	in := &inputJSON{ID: w.id, Message: qn.Message, Schema: qn.Schema, I18n: qn.I18n}

	s.mu.Lock()
	if e.c.State != "running" {
		s.mu.Unlock()
		return plugins.Answer{}, context.Canceled
	}
	e.waiting, e.c.Input = w, in
	snapshot := e.c
	s.mu.Unlock()
	s.publishCall(snapshot)

	select {
	case a := <-w.answer:
		return a, nil // answerCall has taken the question off the call
	case <-ctx.Done():
		s.mu.Lock()
		if e.waiting == w {
			e.waiting, e.c.Input = nil, nil
			e.unanswered = true
		}
		s.mu.Unlock()
		return plugins.Answer{}, ctx.Err()
	}
}

// answerCall is the person's answer to the question their call shows: the form's values (accept), or no (decline),
// or the question closed (cancel), after which a call that fails ends as cancelled.
func (s *Server) answerCall(q *request) error {
	var body struct {
		Question string          `json:"question"`
		Action   string          `json:"action"`
		Content  json.RawMessage `json:"content"`
	}
	if err := decode(q, &body); err != nil {
		return err
	}
	switch {
	case body.Question == "":
		return invalidField("/question", "required", "the question being answered is required")
	case body.Action != "accept" && body.Action != "decline" && body.Action != "cancel":
		return invalidField("/action", "enum", "must be accept, decline or cancel")
	case len(body.Content) > maxArgsBytes:
		return errorf(http.StatusRequestEntityTooLarge, "too_large", "the answer is too large")
	}
	var content map[string]any
	if body.Action == "accept" {
		if len(body.Content) == 0 || string(body.Content) == "null" {
			body.Content = json.RawMessage(`{}`)
		}
		if err := json.Unmarshal(body.Content, &content); err != nil || content == nil {
			return invalidField("/content", "type", "must be a JSON object")
		}
	}
	e, ok := s.call(q.r.PathValue("id"))
	if !ok {
		return notFound("call")
	}

	s.mu.Lock()
	w := e.waiting
	open := w != nil && w.id == body.Question && e.c.State == "running"
	mine := e.person != "" && e.person == string(q.v.Person.ID)
	s.mu.Unlock()
	if !mine {
		return errorf(http.StatusForbidden, "forbidden", "only the person who started the call can answer its question")
	}
	if !open {
		return errorf(http.StatusConflict, "no_question", "the call is not waiting for this answer")
	}
	if content != nil {
		if err := w.form.Validate(content); err != nil {
			fields := describe(w.schema, err.Error())
			for i := range fields {
				if fields[i].Path == "/args" { // describe's name for the whole object
					fields[i].Path = "/content"
				}
			}
			return &wire.Error{
				Status: http.StatusBadRequest, Code: "invalid_input",
				Message: strings.TrimPrefix(fields[0].Path, "/") + ": " + fields[0].Message, Fields: fields,
			}
		}
	}

	s.mu.Lock()
	if e.waiting != w || e.c.State != "running" {
		s.mu.Unlock()
		return errorf(http.StatusConflict, "no_question", "the call is not waiting for this answer")
	}
	e.waiting, e.c.Input = nil, nil
	if body.Action == "cancel" {
		e.dismissed = true
	}
	snapshot := e.c
	s.mu.Unlock()
	w.answer <- plugins.Answer{Action: body.Action, Content: content}
	s.publishCall(snapshot)
	return s.writeJSON(q, http.StatusOK, snapshot)
}

// callProgress stores a progress notification. It runs on the plugin's notification goroutine, so it only copies the
// report; a timer publishes the latest one, at most one event per progressGap per call (ADMIN-API §4: 4 per second).
func (s *Server) callProgress(e *callEntry, p plugins.Progress) {
	pj := &progressJSON{Progress: p.Progress, Total: p.Total, Message: p.Message}
	if len(p.I18n) > 0 {
		pj.MessageI18n = maps.Clone(p.I18n)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if e.c.State != "running" {
		return
	}
	e.c.Progress = pj
	if !e.pending {
		e.pending = true
		wait := max(0, e.lastSent.Add(s.progressGap).Sub(s.now()))
		time.AfterFunc(wait, func() { s.flushProgress(e) })
	}
}

func (s *Server) flushProgress(e *callEntry) {
	s.mu.Lock()
	if !e.pending || e.c.State != "running" {
		s.mu.Unlock()
		return
	}
	e.pending = false
	e.lastSent = s.now()
	snapshot := e.c
	s.mu.Unlock()
	s.publishCall(snapshot)
}

func (s *Server) publishCall(c callJSON) {
	s.events.publish("call", c)
}

func (s *Server) callSnapshot(e *callEntry) callJSON {
	s.mu.Lock()
	defer s.mu.Unlock()
	return e.c
}

// pruneCallsLocked forgets finished calls older than 15 minutes, and the oldest finished ones beyond 100.
func (s *Server) pruneCallsLocked() {
	now := s.now()
	var finished []*callEntry
	for id, e := range s.calls {
		if e.ended.IsZero() {
			continue
		}
		if now.Sub(e.ended) > keepCallsFor {
			delete(s.calls, id)
			continue
		}
		finished = append(finished, e)
	}
	if len(finished) <= keepCalls {
		return
	}
	slices.SortFunc(finished, func(a, b *callEntry) int { return a.ended.Compare(b.ended) })
	for _, e := range finished[:len(finished)-keepCalls] {
		delete(s.calls, e.c.ID)
	}
}

func (s *Server) listCalls(q *request) error {
	state := q.r.URL.Query().Get("state")
	s.mu.Lock()
	s.pruneCallsLocked()
	entries := make([]*callEntry, 0, len(s.calls))
	for _, e := range s.calls {
		if state == "" || e.c.State == state {
			entries = append(entries, e)
		}
	}
	slices.SortFunc(entries, func(a, b *callEntry) int { return b.started.Compare(a.started) })
	items := make([]callJSON, 0, len(entries))
	for _, e := range entries {
		items = append(items, e.c)
	}
	s.mu.Unlock()
	return s.writeJSON(q, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) call(id string) (*callEntry, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.calls[id]
	return e, ok
}

func (s *Server) getCall(q *request) error {
	e, ok := s.call(q.r.PathValue("id"))
	if !ok {
		return notFound("call")
	}
	return s.writeJSON(q, http.StatusOK, s.callSnapshot(e))
}

func (s *Server) cancelCall(q *request) error {
	e, ok := s.call(q.r.PathValue("id"))
	if !ok {
		return notFound("call")
	}
	s.mu.Lock()
	if e.c.State == "running" {
		e.cancelled = true
		e.cancel()
	}
	snapshot := e.c
	s.mu.Unlock()
	return s.writeJSON(q, http.StatusAccepted, snapshot)
}
