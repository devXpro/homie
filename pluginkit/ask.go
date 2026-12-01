package pluginkit

import (
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Questions. A tool asks the person who runs it in the Homie admin for input, then goes on, in one call: its result
// asks (Ask), the hub shows the question in the call's window and runs the tool again with the answer (Answer). This
// is MCP's multi round-trip request (protocol 2026-07-28, SEP-2322) with a form elicitation; the SDK does the client
// side, the hub shows the form.
//
// A round of the tool:
//
//	if r, ok := pluginkit.Answer(req, "code"); ok { // a later round: the answer has come
//		if !r.Accepted() { … the person closed the question: undo what the first round started … }
//		code := r.String("code")
//		… use it, or Ask again (a wrong code) …
//	}
//	… the first round: start, then ask …
//	return pluginkit.Ask("code", q, state), nil, nil
//
// Only the admin shows questions: a tool that asks in a call from an assistant or the CLI fails there with the
// hub's "needs_admin". The tool's timeout (see Timeout) covers the whole call, the person's answers included: give
// it time. A call asks at most 9 times.

// Question is what a tool asks: a message and a small form.
type Question struct {
	// Message says what to do, in English: "Enter the code the TV shows on its screen."
	Message string
	// Schema is the form: a JSON Schema object of primitive properties only (string, number, integer, boolean,
	// string enum), as MCP elicitation allows; e.g. {"type":"object","properties":{"code":{"type":"string",
	// "title":"Code","minLength":1}},"required":["code"]}.
	Schema map[string]any
	// I18n holds Message and the property labels translated, by language ("ru"). Optional.
	I18n map[string]QuestionText
}

// QuestionText is a question's message and property labels in one language.
type QuestionText struct {
	Message    string
	Properties map[string]string // property name → label, e.g. "code" → "Код с экрана"
}

// Ask returns the result that asks q. key names the question; Answer reads the reply under it in the next round.
// state comes back unchanged in that round (State): keep there what the round needs, e.g. the id of what the first
// round started. It passes through the hub, so a plugin that needs more than an id there must protect it.
func Ask(key string, q Question, state string) *mcp.CallToolResult {
	p := &mcp.ElicitParams{Mode: "form", Message: q.Message}
	if q.Schema != nil {
		p.RequestedSchema = q.Schema
	}
	if i18n := questionI18n(q.I18n); len(i18n) > 0 {
		p.Meta = mcp.Meta{MetaI18n: i18n}
	}
	return &mcp.CallToolResult{InputRequests: mcp.InputRequestMap{key: p}, RequestState: state}
}

func questionI18n(texts map[string]QuestionText) map[string]any {
	out := map[string]any{}
	for lang, t := range texts {
		entry := map[string]any{}
		if t.Message != "" {
			entry["message"] = t.Message
		}
		if len(t.Properties) > 0 {
			props := make(map[string]any, len(t.Properties))
			for k, v := range t.Properties {
				props[k] = v
			}
			entry["properties"] = props
		}
		if len(entry) > 0 {
			out[lang] = entry
		}
	}
	return out
}

// Reply is the person's answer to a question.
type Reply struct {
	// Action is "accept" (the form was sent), "decline" (they said no) or "cancel" (they closed the question).
	Action string
	// Content holds the form's values when Action is "accept".
	Content map[string]any
}

// Accepted reports whether the person sent the form.
func (r Reply) Accepted() bool { return r.Action == "accept" }

// String returns the text value of the property name, trimmed; "" when it is missing or not a string.
func (r Reply) String(name string) string {
	s, _ := r.Content[name].(string)
	return strings.TrimSpace(s)
}

// Answer returns the reply to the question key in a round the hub ran because of Ask; ok is false in the first round.
func Answer(req *mcp.CallToolRequest, key string) (Reply, bool) {
	if req == nil || req.Params == nil {
		return Reply{}, false
	}
	res, ok := req.Params.InputResponses[key].(*mcp.ElicitResult)
	if !ok || res == nil {
		return Reply{}, false
	}
	return Reply{Action: res.Action, Content: res.Content}, true
}

// State returns the state Ask passed in the round before; "" in the first round.
func State(req *mcp.CallToolRequest) string {
	if req == nil || req.Params == nil {
		return ""
	}
	return req.Params.RequestState
}
