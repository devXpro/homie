package admin

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/devXpro/homie/internal/hub"
)

// startAsking starts tv_code as Alice and waits until it shows its first question; it returns the call id and the
// question.
func startAsking(t *testing.T, e *env) (string, map[string]any) {
	t.Helper()
	e.host.setTools(append(testTools(), codeTool))
	r := e.do(call{method: "POST", path: "/tools/tv_code/calls", tok: "tok-alice", body: `{"args":{}}`})
	expect(t, r, 202, "")
	id := r.body["id"].(string)
	return id, waitQuestion(t, e, id, "")
}

// waitQuestion waits until the call shows a question other than the one with the id old, and returns it.
func waitQuestion(t *testing.T, e *env, id, old string) map[string]any {
	t.Helper()
	var in map[string]any
	waitUntil(t, "a question", func() bool {
		in, _ = e.do(call{method: "GET", path: "/calls/" + id, tok: "tok-alice"}).body["input"].(map[string]any)
		return in != nil && in["id"] != old
	})
	return in
}

func answer(e *env, id, tok, body string) reply {
	return e.do(call{method: "POST", path: "/calls/" + id + "/input", tok: tok, body: body})
}

func waitState(t *testing.T, e *env, id, state string) reply {
	t.Helper()
	var r reply
	waitUntil(t, "state "+state, func() bool {
		r = e.do(call{method: "GET", path: "/calls/" + id, tok: "tok-alice"})
		return r.body["state"] == state
	})
	return r
}

func TestQuestionAnswered(t *testing.T) {
	e := newEnv(t)
	id, in := startAsking(t, e)
	qid, _ := in["id"].(string)
	if !strings.HasPrefix(qid, "q_") || in["message"] != "Enter the code." {
		t.Fatalf("question = %v", in)
	}
	schema, _ := json.Marshal(in["schema"])
	i18n, _ := json.Marshal(in["i18n"])
	if !strings.Contains(string(schema), `"required":["code"]`) || string(i18n) != `{"ru":{"message":"Введите код.","properties":{"code":"Код"}}}` {
		t.Errorf("question form %s, texts %s", schema, i18n)
	}

	body := func(q, rest string) string { return `{"question":"` + q + `",` + rest + `}` }
	// Only the person who started the call answers, and only the question it shows.
	expect(t, answer(e, id, "tok-bella", body(qid, `"action":"accept","content":{"code":"1234"}`)), 403, "forbidden")
	expect(t, answer(e, id, "tok-alice", body("q_other", `"action":"accept","content":{"code":"1234"}`)), 409, "no_question")
	expect(t, answer(e, "c_none", "tok-alice", body(qid, `"action":"cancel"`)), 404, "not_found")
	// The request itself, then the form.
	expect(t, answer(e, id, "tok-alice", `{"action":"accept","content":{"code":"1234"}}`), 400, "invalid_args")
	expect(t, answer(e, id, "tok-alice", body(qid, `"action":"maybe"`)), 400, "invalid_args")
	expect(t, answer(e, id, "tok-alice", body(qid, `"action":"accept","content":[1]`)), 400, "invalid_args")
	r := answer(e, id, "tok-alice", body(qid, `"action":"accept","content":{"code":"12"}`))
	expect(t, r, 400, "invalid_input")
	if f := r.body["fields"].([]any)[0].(map[string]any); f["path"] != "/code" || f["code"] != "minLength" {
		t.Errorf("fields = %v", r.body["fields"])
	}
	r = answer(e, id, "tok-alice", body(qid, `"action":"accept","content":{}`))
	if expect(t, r, 400, "invalid_input"); r.body["fields"].([]any)[0].(map[string]any)["path"] != "/code" {
		t.Errorf("fields = %v", r.body["fields"])
	}

	// A wrong code: the tool asks again, with a new question; the old one is closed.
	r = answer(e, id, "tok-alice", body(qid, `"action":"accept","content":{"code":"9999"}`))
	if expect(t, r, 200, ""); r.body["input"] != nil || r.body["state"] != "running" {
		t.Errorf("answered = %s", r.raw)
	}
	again := waitQuestion(t, e, id, qid)
	if again["message"] != "Wrong code, again." {
		t.Errorf("second question = %v", again)
	}
	expect(t, answer(e, id, "tok-alice", body(qid, `"action":"accept","content":{"code":"1234"}`)), 409, "no_question")

	// The right code: the call goes on and ends.
	expect(t, answer(e, id, "tok-alice", body(again["id"].(string), `"action":"accept","content":{"code":"1234"}`)), 200, "")
	r = waitState(t, e, id, "ok")
	if r.body["result"].(map[string]any)["text"] != "Paired." || r.body["input"] != nil {
		t.Errorf("finished = %s", r.raw)
	}
	expect(t, answer(e, id, "tok-alice", body(again["id"].(string), `"action":"cancel"`)), 409, "no_question")
	if c := e.host.lastCall(); c.Name != "tv_code" || c.Caller.Via != "admin" {
		t.Errorf("last call = %+v", c)
	}
}

// TestQuestionClosed: closing the question lets the tool undo what it started, and the call ends as cancelled.
func TestQuestionClosed(t *testing.T) {
	e := newEnv(t)
	id, in := startAsking(t, e)
	expect(t, answer(e, id, "tok-alice", `{"question":"`+in["id"].(string)+`","action":"cancel"}`), 200, "")
	r := waitState(t, e, id, "cancelled")
	if r.body["result"] != nil || r.body["input"] != nil {
		t.Errorf("cancelled call = %s", r.raw)
	}
}

// TestQuestionEnds: a call cancelled or timed out while it shows a question ends without it.
func TestQuestionEnds(t *testing.T) {
	e := newEnv(t)
	id, _ := startAsking(t, e)
	expect(t, e.do(call{method: "DELETE", path: "/calls/" + id, tok: "tok-alice"}), 202, "")
	if r := waitState(t, e, id, "cancelled"); r.body["input"] != nil {
		t.Errorf("cancelled call = %s", r.raw)
	}

	quick := codeTool
	quick.Timeout = 150 * time.Millisecond
	e.host.setTools(append(testTools(), quick))
	r := e.do(call{method: "POST", path: "/tools/tv_code/calls", tok: "tok-alice", body: `{}`})
	expect(t, r, 202, "")
	r = waitState(t, e, r.body["id"].(string), "error")
	if r.body["input"] != nil || r.body["error"].(map[string]any)["code"] != "no_answer" {
		t.Errorf("timed out call = %s", r.raw)
	}
}

// TestQuestionOnTheSocket: the CLI cannot show a question, so the call fails with needs_admin.
func TestQuestionOnTheSocket(t *testing.T) {
	e := newEnv(t)
	e.host.setTools(append(testTools(), codeTool))
	_, err := e.command("tool call", []string{"tv_code"}, "")
	if err == nil || !strings.Contains(err.Error(), "needs_admin") || !strings.Contains(err.Error(), "Homie admin") {
		t.Fatalf("tool call tv_code = %v", err)
	}
	if got := callError(hub.ErrNoOneToAsk, 0); got.Code != "needs_admin" {
		t.Errorf("callError = %+v", got)
	}
}
