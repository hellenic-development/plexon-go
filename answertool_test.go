package plexon_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/hellenic-development/plexon-go"
	"github.com/hellenic-development/plexon-go/internal/fakeserver"
)

// The exchange vectors of testdata/answertool (Plan 83's contract, 8.2). The
// files are shared byte for byte with the C# library, so the shape is plain
// JSON: a neutral picture of the request, the server's replies as bodies, the
// request bodies the library must send, and what the caller gets back.

type exchangeFormat struct {
	Name      string          `json:"name"`
	Schema    json.RawMessage `json:"schema"`
	Strict    bool            `json:"strict"`
	SkipCheck bool            `json:"skip_check"`
	Delivery  string          `json:"delivery"`
}

type exchangeRequest struct {
	Model        string           `json:"model"`
	Mode         string           `json:"mode"`
	Stream       bool             `json:"stream"`
	SmallPrompt  bool             `json:"small_prompt"`
	Instructions string           `json:"instructions"`
	Messages     []plexon.Message `json:"messages"`
	Tools        []struct {
		Name        string          `json:"name"`
		Description string          `json:"description"`
		InputSchema json.RawMessage `json:"inputSchema"`
	} `json:"tools"`
	ToolChoice     string           `json:"tool_choice"`
	WebTools       *plexon.WebTools `json:"web_tools"`
	Knowledge      bool             `json:"knowledge"`
	MaxRepairCalls int              `json:"max_repair_calls"`
	Format         *exchangeFormat  `json:"format"`
}

type exchangeResponse struct {
	Response  string `json:"response"`
	ToolCalls []struct {
		ID        string `json:"id"`
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"tool_calls"`
	Mends []struct {
		Kind  string `json:"kind"`
		Count int    `json:"count"`
	} `json:"mends"`
	Repairs int `json:"repairs"`
	// FormatHeld is the server's word on the last answer (contract B7),
	// absent when false.
	FormatHeld bool                   `json:"format_held"`
	Problems   []plexon.SchemaProblem `json:"problems"`
	Message    string                 `json:"message"`
}

type exchangeVector struct {
	Name     string            `json:"name"`
	Request  exchangeRequest   `json:"request"`
	Refused  string            `json:"refused"`
	Replies  []string          `json:"replies"`
	Wires    []string          `json:"wires"`
	Response *exchangeResponse `json:"response"`
}

// chatRequest maps the neutral picture to a ChatRequest.
func (r exchangeRequest) chatRequest() plexon.ChatRequest {
	req := plexon.ChatRequest{
		Messages:       r.Messages,
		Model:          plexon.Model(r.Model),
		Mode:           plexon.Mode(r.Mode),
		SmallPrompt:    r.SmallPrompt,
		Instructions:   r.Instructions,
		ToolChoice:     r.ToolChoice,
		WebTools:       r.WebTools,
		MaxRepairCalls: r.MaxRepairCalls,
	}
	for _, t := range r.Tools {
		req.Tools = append(req.Tools, plexon.Tool{Name: t.Name, Description: t.Description, InputSchema: t.InputSchema})
	}
	if r.Knowledge {
		req.Knowledge = &plexon.KnowledgeAsk{}
	}
	if f := r.Format; f != nil {
		req.ResponseFormat = &plexon.ResponseFormat{Name: f.Name, Schema: f.Schema, Strict: f.Strict, SkipCheck: f.SkipCheck, Delivery: plexon.Delivery(f.Delivery)}
	}
	return req
}

func loadExchanges(t *testing.T) map[string][]exchangeVector {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join("testdata", "answertool", "*.json"))
	if err != nil || len(paths) == 0 {
		t.Fatalf("no vectors in testdata/answertool (%v)", err)
	}
	out := map[string][]exchangeVector{}
	for _, p := range paths {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		dec := json.NewDecoder(strings.NewReader(string(b)))
		dec.DisallowUnknownFields()
		var vs []exchangeVector
		if err := dec.Decode(&vs); err != nil || len(vs) == 0 {
			t.Fatalf("%s: %d vectors (%v)", p, len(vs), err)
		}
		out[filepath.Base(p)] = vs
	}
	return out
}

func TestAnswerToolVectors(t *testing.T) {
	for file, vs := range loadExchanges(t) {
		for _, v := range vs {
			t.Run(file+"/"+v.Name, func(t *testing.T) { runExchange(t, v) })
		}
	}
}

// Any other string in Delivery is refused before sending, after the format's
// own tests and before the two refusals of the answer tool.
func TestAnswerToolDeliveryValueRefused(t *testing.T) {
	c, fs := newClient(t, companyKey)
	acct := c.Account("a")
	for name, tc := range map[string]struct {
		f    *plexon.ResponseFormat
		want string
	}{
		"an unknown value": {&plexon.ResponseFormat{Name: "answer", Schema: answerSchema, Delivery: "json"},
			`plexon: invalid response format: delivery "json" is not auto, tool or format`},
		"the compile comes first": {&plexon.ResponseFormat{Name: "answer", Schema: patternSchema, Delivery: "json"},
			`plexon: invalid response format: schema keyword "pattern" at /properties/code/pattern is not supported by the check; set SkipCheck to send the schema as written`},
		"the value comes before the answer tool's name": {&plexon.ResponseFormat{Name: "answer", Schema: answerSchema, Delivery: "Tool"},
			`plexon: invalid response format: delivery "Tool" is not auto, tool or format`},
	} {
		t.Run(name, func(t *testing.T) {
			req := plexon.ChatRequest{Messages: []plexon.Message{plexon.UserText("x")}, ResponseFormat: tc.f, Tools: []plexon.Tool{{Name: plexon.AnswerToolName}}}
			_, errChat := acct.Chat(context.Background(), req)
			_, errStream := acct.ChatStream(context.Background(), req)
			for _, err := range []error{errChat, errStream} {
				if err == nil || err.Error() != tc.want || !errors.Is(err, plexon.ErrInvalidResponseFormat) {
					t.Errorf("err\n got %v\nwant %s", err, tc.want)
				}
			}
		})
	}
	if n := len(fs.Requests()); n != 0 {
		t.Errorf("%d requests were sent", n)
	}
}

// The answer tool is added to a new slice: the caller's Tools keeps its
// length, its capacity and its contents, and the spare room behind it stays
// empty, on a plain call and on a stream.
func TestAnswerToolLeavesTheCallersToolsAlone(t *testing.T) {
	c, fs := newClient(t, companyKey)
	fs.On("POST /api/v1/chat", fakeserver.JSON(200, `{"success":true,"response":"","tool_calls":[{"id":"call_1","type":"function","function":{"name":"submit_answer","arguments":"{\"ok\":true}"}}]}`))
	tools := make([]plexon.Tool, 1, 4)
	tools[0] = weatherTool
	req := plexon.ChatRequest{Messages: []plexon.Message{plexon.UserText("x")}, Tools: tools, ResponseFormat: plexon.JSONSchema("answer", answerSchema)}
	if _, err := c.Account("a").Chat(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	s, err := c.Account("a").ChatStream(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Collect(); err != nil {
		t.Fatal(err)
	}
	if len(req.Tools) != 1 || cap(req.Tools) != 4 || !reflect.DeepEqual(req.Tools[0], weatherTool) {
		t.Errorf("the caller's tools changed: len %d cap %d %+v", len(req.Tools), cap(req.Tools), req.Tools)
	}
	if spare := tools[:2]; !reflect.DeepEqual(spare[1], plexon.Tool{}) {
		t.Errorf("the answer tool was written into the caller's backing array: %+v", spare[1])
	}
	for i, r := range fs.Requests() {
		var body struct {
			MCPTools []plexon.Tool `json:"mcp_tools"`
		}
		if err := json.Unmarshal(r.Body, &body); err != nil || len(body.MCPTools) != 2 || body.MCPTools[1].Name != plexon.AnswerToolName {
			t.Errorf("request %d did not carry the answer tool: %s", i, r.Body)
		}
	}
}

// runExchange runs one vector against the fake: the refusal, or every body
// sent, in count, and what the caller got back.
func runExchange(t *testing.T, v exchangeVector) {
	t.Helper()
	c, fs := newClient(t, companyKey)
	replies := v.Replies
	if len(replies) == 0 {
		// A vector that pins the body only: any reply serves.
		replies = []string{`{"success":true,"response":""}`}
	}
	for _, r := range replies {
		fs.On("POST /api/v1/chat", fakeserver.JSON(200, r))
	}
	req := v.Request.chatRequest()
	var resp *plexon.ChatResponse
	var err error
	if v.Request.Stream {
		var s *plexon.ChatStream
		if s, err = c.Account("a").ChatStream(context.Background(), req); err == nil {
			resp, err = s.Collect()
		}
	} else {
		resp, err = c.Account("a").Chat(context.Background(), req)
	}
	sent := fs.Requests()

	if v.Refused != "" {
		if err == nil {
			t.Fatalf("no refusal, want %q", v.Refused)
		}
		core := err.Error()
		if rest, ok := strings.CutPrefix(core, "plexon: invalid response format: "); ok {
			core = rest
			if !errors.Is(err, plexon.ErrInvalidResponseFormat) {
				t.Errorf("%v is not ErrInvalidResponseFormat", err)
			}
		} else {
			core = strings.TrimPrefix(core, "plexon: ")
		}
		if core != v.Refused {
			t.Errorf("refusal\n got %s\nwant %s", core, v.Refused)
		}
		if len(sent) != 0 {
			t.Errorf("%d requests reached the server, want none", len(sent))
		}
		return
	}

	if len(sent) != len(v.Wires) {
		t.Errorf("%d requests reached the server, want %d", len(sent), len(v.Wires))
	}
	for i := range min(len(sent), len(v.Wires)) {
		if got := string(sent[i].Body); got != v.Wires[i] {
			t.Errorf("body %d:\n got %s\nwant %s", i, got, v.Wires[i])
		}
	}
	if v.Response == nil {
		return
	}
	if resp == nil {
		t.Fatalf("no response (err %v)", err)
	}
	want := v.Response
	var se *plexon.SchemaError
	if len(want.Problems) == 0 {
		if err != nil {
			t.Errorf("err = %v, want none", err)
		}
	} else {
		if !errors.As(err, &se) {
			t.Fatalf("err = %v, want a *SchemaError", err)
		}
		if !reflect.DeepEqual(se.Problems, want.Problems) {
			t.Errorf("problems\n got %+v\nwant %+v", se.Problems, want.Problems)
		}
		if se.Response != resp {
			t.Error("the error's Response is not the response returned")
		}
	}
	if resp.Response != want.Response {
		t.Errorf("response = %q, want %q", resp.Response, want.Response)
	}
	var calls []string
	for _, tc := range resp.ToolCalls {
		calls = append(calls, tc.ID+" "+tc.Function.Name+" "+tc.Function.Arguments)
	}
	var wantCalls []string
	for _, tc := range want.ToolCalls {
		wantCalls = append(wantCalls, tc.ID+" "+tc.Name+" "+tc.Arguments)
	}
	if !reflect.DeepEqual(calls, wantCalls) {
		t.Errorf("tool calls\n got %q\nwant %q", calls, wantCalls)
	}
	var mends, wantMends []plexon.Mend
	mends = resp.Mends
	for _, m := range want.Mends {
		wantMends = append(wantMends, plexon.Mend{Kind: plexon.MendKind(m.Kind), Count: m.Count})
	}
	if len(mends) != 0 || len(wantMends) != 0 {
		if !reflect.DeepEqual(mends, wantMends) {
			t.Errorf("mends = %+v, want %+v", mends, wantMends)
		}
	}
	if len(resp.Repairs) != want.Repairs {
		t.Errorf("%d repairs, want %d", len(resp.Repairs), want.Repairs)
	}
	if resp.FormatHeld != want.FormatHeld {
		t.Errorf("format_held = %v, want %v", resp.FormatHeld, want.FormatHeld)
	}
	b, merr := json.Marshal(resp.Message())
	if merr != nil {
		t.Fatal(merr)
	}
	if string(b) != want.Message {
		t.Errorf("message\n got %s\nwant %s", b, want.Message)
	}
}
