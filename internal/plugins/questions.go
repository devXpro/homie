package plugins

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/devXpro/homie/internal/hub"
	"github.com/devXpro/homie/pluginkit"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// A tool asks the person who runs it a question the MCP 2026-07-28 way (multi round-trip requests, SEP-2322): its
// result carries input requests instead of content, the client fulfils them and calls the tool again with the
// answers. The SDK's client does that loop inside CallTool and fulfils an elicitation with the session's
// ElicitationHandler, under the context of that CallTool. So a question reaches the call that asked it through the
// context: Host.elicit finds the call's question function there (WithQuestions).

// Question is what a running tool asks: a message and a small form.
type Question struct {
	Message string
	// Schema is the requested JSON Schema: an object of primitive properties (the SDK has checked that).
	Schema json.RawMessage
	// I18n holds Message and the property labels translated, by language ("ru").
	I18n map[string]QuestionText
}

// QuestionText is a question's message and property labels in one language.
type QuestionText struct {
	Message    string            `json:"message,omitempty"`
	Properties map[string]string `json:"properties,omitempty"`
}

// Answer is the person's reply to a question: Action "accept" with Content, "decline" or "cancel".
type Answer struct {
	Action  string
	Content map[string]any
}

type questionsKey struct{}

// WithQuestions returns a context that lets the tool Host.Call runs ask questions: each one goes to fn, which shows
// it to the person and returns their answer; an error from fn fails the call. Without it a question fails the call
// with hub.ErrNoOneToAsk.
func WithQuestions(ctx context.Context, fn func(context.Context, Question) (Answer, error)) context.Context {
	return context.WithValue(ctx, questionsKey{}, fn)
}

func questionsFunc(ctx context.Context) func(context.Context, Question) (Answer, error) {
	fn, _ := ctx.Value(questionsKey{}).(func(context.Context, Question) (Answer, error))
	return fn
}

// elicit is the ElicitationHandler of every plugin session. A question of a tool call arrives under that call's
// context. A server-initiated request of an older protocol (or one outside any call) finds no question function there
// and is refused, as is anything but a form.
func (h *Host) elicit(ctx context.Context, plugin string, req *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
	fn := questionsFunc(ctx)
	if fn == nil {
		return nil, hub.ErrNoOneToAsk
	}
	p := req.Params
	if p == nil || (p.Mode != "" && p.Mode != "form") {
		return nil, errors.New("a question must be a form")
	}
	q := Question{Message: p.Message, I18n: questionI18n(p.Meta)}
	if p.RequestedSchema != nil {
		raw, err := json.Marshal(p.RequestedSchema)
		if err != nil {
			return nil, fmt.Errorf("the question's form: %w", err)
		}
		q.Schema = raw
	}
	if len(q.Schema) == 0 || string(q.Schema) == "null" {
		q.Schema = json.RawMessage(`{"type":"object","properties":{}}`)
	}
	h.log.Info("a tool asks a question", "plugin", plugin)
	a, err := fn(ctx, q)
	if err != nil {
		return nil, err
	}
	return &mcp.ElicitResult{Action: a.Action, Content: a.Content}, nil
}

// questionI18n reads the elicitation _meta "homie/i18n": {"<lang>": {"message": "…", "properties": {"<name>": "…"}}},
// skipping anything malformed.
func questionI18n(meta mcp.Meta) map[string]QuestionText {
	langs, _ := meta[pluginkit.MetaI18n].(map[string]any)
	var out map[string]QuestionText
	for lang, v := range langs {
		entry, ok := v.(map[string]any)
		if !ok || !langRe.MatchString(lang) {
			continue
		}
		var text QuestionText
		text.Message, _ = entry["message"].(string)
		props, _ := entry["properties"].(map[string]any)
		for name, label := range props {
			if s, ok := label.(string); ok && s != "" {
				if text.Properties == nil {
					text.Properties = map[string]string{}
				}
				text.Properties[name] = s
			}
		}
		if text.Message == "" && len(text.Properties) == 0 {
			continue
		}
		if out == nil {
			out = map[string]QuestionText{}
		}
		out[lang] = text
	}
	return out
}
