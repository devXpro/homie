package pluginkit

import (
	"encoding/json"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestAsk(t *testing.T) {
	res := Ask("code", Question{
		Message: "Enter the code.",
		Schema:  map[string]any{"type": "object", "properties": map[string]any{"code": map[string]any{"type": "string"}}},
		I18n: map[string]QuestionText{
			"ru": {Message: "Введите код.", Properties: map[string]string{"code": "Код"}},
			"uk": {}, // empty: left out
		},
	}, "p_1")
	if res.RequestState != "p_1" || len(res.Content) != 0 || res.StructuredContent != nil {
		t.Fatalf("result = %+v", res)
	}
	p, ok := res.InputRequests["code"].(*mcp.ElicitParams)
	if !ok || len(res.InputRequests) != 1 || p.Mode != "form" || p.Message != "Enter the code." {
		t.Fatalf("input requests = %+v", res.InputRequests)
	}
	got, _ := json.Marshal(p)
	want := `{"_meta":{"homie/i18n":{"ru":{"message":"Введите код.","properties":{"code":"Код"}}}},"mode":"form",` +
		`"message":"Enter the code.","requestedSchema":{"properties":{"code":{"type":"string"}},"type":"object"}}`
	if string(got) != want {
		t.Errorf("elicitation =\n%s\nwant\n%s", got, want)
	}
	if p := Ask("ok", Question{Message: "Sure?"}, "").InputRequests["ok"].(*mcp.ElicitParams); p.RequestedSchema != nil || p.Meta != nil {
		t.Errorf("a question without a form or texts = %+v", p)
	}
}

func TestAnswer(t *testing.T) {
	req := &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{
		InputResponses: mcp.InputResponseMap{"code": &mcp.ElicitResult{Action: "accept", Content: map[string]any{"code": " 1234 ", "n": 2}}},
		RequestState:   "p_1",
	}}
	r, ok := Answer(req, "code")
	if !ok || !r.Accepted() || r.String("code") != "1234" || r.String("n") != "" || r.String("missing") != "" {
		t.Errorf("Answer = %+v, %v", r, ok)
	}
	if State(req) != "p_1" {
		t.Errorf("State = %q", State(req))
	}
	if _, ok := Answer(req, "other"); ok {
		t.Error("an answer to a question never asked")
	}
	if r, ok := Answer(&mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{InputResponses: mcp.InputResponseMap{
		"code": &mcp.ElicitResult{Action: "cancel"},
	}}}, "code"); !ok || r.Accepted() || r.Action != "cancel" {
		t.Errorf("a closed question = %+v, %v", r, ok)
	}
	for _, req := range []*mcp.CallToolRequest{nil, {}, {Params: &mcp.CallToolParamsRaw{}}} {
		if _, ok := Answer(req, "code"); ok || State(req) != "" {
			t.Errorf("first round %+v answered", req)
		}
	}
}
