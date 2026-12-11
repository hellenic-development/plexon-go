package plexon_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/hellenic-development/plexon-go"
	"github.com/hellenic-development/plexon-go/internal/fakeserver"
)

// The repair calls of Plan 83 (the contract's section 7), the parts the
// shared vectors cannot hold: failures inside a repair, the attempts on the
// response, RepairRequest against the loop, concurrent calls, and the full
// tool loop run as a caller runs it.

// answerCall is a whole reply that calls the answer tool with args.
func answerCall(id, args string) string {
	b, _ := json.Marshal(args)
	return `{"success":true,"response":"","tool_calls":[{"id":"` + id + `","type":"function","function":{"name":"submit_answer","arguments":` + string(b) + `}}],` + chatUsage + `}`
}

// hangUp closes the connection without an answer: a transport failure.
func hangUp(w http.ResponseWriter, _ *http.Request) {
	conn, _, err := w.(http.Hijacker).Hijack()
	if err == nil {
		conn.Close()
	}
}

// A call with MaxRepairCalls unset reaches the server once, on a plain call
// and on a stream, and the miss comes back with no attempts.
func TestNoRepairUnlessAsked(t *testing.T) {
	req := answerRequest(answerSchema)
	t.Run("plain", func(t *testing.T) {
		c, fs := newClient(t, companyKey)
		fs.On("POST /api/v1/chat", fakeserver.JSON(200, answerCall("call_1", `{"ok":"yes"}`)))
		resp, err := c.Account("a").Chat(context.Background(), req)
		if !errors.Is(err, plexon.ErrSchemaMismatch) || resp == nil || len(resp.Repairs) != 0 {
			t.Errorf("resp %+v, err %v", resp, err)
		}
		if n := len(fs.Requests()); n != 1 {
			t.Errorf("%d requests, want 1", n)
		}
	})
	t.Run("stream", func(t *testing.T) {
		s, fs := openAnswerStream(t, req, streamed(piece("call_1", "submit_answer", `{"ok":"yes"}`)))
		resp, err := s.Collect()
		if !errors.Is(err, plexon.ErrSchemaMismatch) || resp == nil || len(resp.Repairs) != 0 {
			t.Errorf("resp %+v, err %v", resp, err)
		}
		if n := len(fs.Requests()); n != 1 {
			t.Errorf("%d requests, want 1", n)
		}
	})
}

// A repair call that fails ends the repairs: the error is a *RepairError
// that unwraps to the call's own error and is not a mismatch, and the
// response returned beside it is the last answer served, which the error
// also holds.
func TestRepairCallThatFails(t *testing.T) {
	miss := answerCall("call_1", `{"ok":"yes"}`)
	missProblems := []plexon.SchemaProblem{{Path: "/ok", Keyword: "type", Message: "expected boolean, got string"}}
	for name, tc := range map[string]struct {
		fail    http.HandlerFunc
		apiErr  bool
		stream  bool
		earlier int // misses served before the failing call
	}{
		"a transport failure":                {fail: hangUp},
		"an HTTP error":                      {fail: fakeserver.Error(503, "server_restarting", "Back in a moment."), apiErr: true},
		"an HTTP error on the second repair": {fail: fakeserver.Error(500, "internal_error", "Something broke."), apiErr: true, earlier: 1},
		"an HTTP error after a stream":       {fail: fakeserver.Error(503, "server_restarting", "Back in a moment."), apiErr: true, stream: true},
	} {
		t.Run(name, func(t *testing.T) {
			c, fs := newClient(t, companyKey)
			req := answerRequest(answerSchema)
			req.MaxRepairCalls = 3
			var resp *plexon.ChatResponse
			var err error
			if tc.stream {
				fs.On("POST /api/v1/chat", streamed(piece("call_1", "submit_answer", `{"ok":"yes"}`)), tc.fail)
				s, serr := c.Account("a").ChatStream(context.Background(), req)
				if serr != nil {
					t.Fatal(serr)
				}
				resp, err = s.Collect()
			} else {
				answers := []http.HandlerFunc{fakeserver.JSON(200, miss)}
				for range tc.earlier {
					answers = append(answers, fakeserver.JSON(200, answerCall("call_2", `{"ok":"no"}`)))
				}
				fs.On("POST /api/v1/chat", append(answers, tc.fail)...)
				resp, err = c.Account("a").Chat(context.Background(), req)
			}
			var re *plexon.RepairError
			if !errors.As(err, &re) {
				t.Fatalf("err = %v (%T), want a *RepairError", err, err)
			}
			if errors.Is(err, plexon.ErrSchemaMismatch) {
				t.Error("a failed repair call matches ErrSchemaMismatch")
			}
			if want := "plexon: repair call " + string(rune('1'+tc.earlier)) + " failed: " + re.Err.Error(); err.Error() != want {
				t.Errorf("text\n got %s\nwant %s", err, want)
			}
			var pe *plexon.Error
			if errors.As(err, &pe) != tc.apiErr {
				t.Errorf("errors.As(*plexon.Error) = %v, want %v (%v)", !tc.apiErr, tc.apiErr, err)
			}
			if resp == nil || re.Response != resp {
				t.Fatalf("the response beside the error is not the error's: %+v", resp)
			}
			if len(resp.Repairs) != tc.earlier {
				t.Errorf("%d attempts on the response, want %d", len(resp.Repairs), tc.earlier)
			}
			wantText, wantProblems := `{"ok":"yes"}`, missProblems
			if tc.earlier > 0 {
				wantText, wantProblems = `{"ok":"no"}`, []plexon.SchemaProblem{{Path: "/ok", Keyword: "type", Message: "expected boolean, got string"}}
			}
			if resp.Response != wantText || !reflect.DeepEqual(re.Problems, wantProblems) {
				t.Errorf("response %q, problems %+v", resp.Response, re.Problems)
			}
			wantServed(t, resp)
			if n := len(fs.Requests()); n != 2+tc.earlier {
				t.Errorf("%d requests, want %d: a failed call is never sent again", n, 2+tc.earlier)
			}
		})
	}
}

// After the last repair misses, the *SchemaError holds the last response,
// whose Repairs list every earlier answer with its own usage, charge and
// problems. The first answer keeps the knowledge it was handed.
func TestRepairsThatAllMissKeepEveryAttempt(t *testing.T) {
	c, fs := newClient(t, companyKey)
	first := `{"success":true,"response":"","tool_calls":[{"id":"call_1","type":"function","function":{"name":"submit_answer","arguments":"{}"}}],"knowledge":{"served":true,"passages":[],"chars":0},` + chatUsage + `}`
	fs.On("POST /api/v1/chat", fakeserver.JSON(200, first), fakeserver.JSON(200, plainAnswer("no")), fakeserver.JSON(200, answerCall("call_3", `{"ok":1}`)))
	req := answerRequest(answerSchema)
	req.MaxRepairCalls = 2
	req.Knowledge = &plexon.KnowledgeAsk{}
	resp, err := c.Account("a").Chat(context.Background(), req)
	var se *plexon.SchemaError
	if !errors.As(err, &se) || se.Response != resp {
		t.Fatalf("err = %v", err)
	}
	if want := []plexon.SchemaProblem{{Path: "/ok", Keyword: "type", Message: "expected boolean, got integer"}}; !reflect.DeepEqual(se.Problems, want) {
		t.Errorf("problems = %+v", se.Problems)
	}
	if len(resp.Repairs) != 2 {
		t.Fatalf("%d attempts, want 2", len(resp.Repairs))
	}
	wantProblems := [][]plexon.SchemaProblem{
		{{Keyword: "required", Message: `missing required property "ok"`}},
		{{Message: "not a JSON document"}},
	}
	for i, a := range resp.Repairs {
		wantServed(t, a.Response)
		if len(a.Response.Repairs) != 0 {
			t.Errorf("attempt %d carries attempts of its own", i)
		}
		if !reflect.DeepEqual(a.Problems, wantProblems[i]) {
			t.Errorf("attempt %d problems = %+v", i, a.Problems)
		}
	}
	if k := resp.Repairs[0].Response.Knowledge; k == nil || !k.Served {
		t.Errorf("the first answer lost its knowledge: %+v", k)
	}
	if resp.Knowledge != nil {
		t.Errorf("the last answer has knowledge it was not handed: %+v", resp.Knowledge)
	}
	if resp.Repairs[0].Response.Response != "{}" || resp.Repairs[1].Response.Response != "no" {
		t.Errorf("attempts = %q, %q", resp.Repairs[0].Response.Response, resp.Repairs[1].Response.Response)
	}
	if n := len(fs.Requests()); n != 3 {
		t.Errorf("%d requests, want 3", n)
	}
}

// held is a whole chat answer whose model holds a format as it writes:
// body with "format_held":true added as its last member.
func held(body string) string {
	return strings.TrimSuffix(body, "}") + `,"format_held":true}`
}

// RepairRequest answers the request the loop sends, byte for byte, in the
// form B3 of the contract picks: the held form when the answer that missed
// says FormatHeld and went out as the answer tool unwrapped, otherwise the
// form the answer came in.
func TestRepairRequestIsTheLoopsRequest(t *testing.T) {
	arr := json.RawMessage(`{"type":"array","items":{"type":"string"}}`)
	for name, tc := range map[string]struct {
		schema json.RawMessage
		reply  string
		format bool
	}{
		"the text form":                      {answerSchema, plainAnswer("It is fine."), false},
		"the tool form":                      {answerSchema, answerCall("call_1", `{"ok":"yes"}`), false},
		"the tool form, unwrapped":           {arr, answerCall("call_1", `{"answer":[1]}`), false},
		"the text form, with format":         {answerSchema, plainAnswer("```json\n{\"ok\":1}\n```"), true},
		"the held form, from an answer call": {answerSchema, held(answerCall("call_1", `{"ok":"yes"}`)), false},
		"the held form, from text":           {answerSchema, held(plainAnswer("It is fine.")), false},
		"held and wrapped: the tool form":    {arr, held(answerCall("call_1", `{"answer":[1]}`)), false},
		"held with format: the text form":    {answerSchema, held(plainAnswer(`{"ok":1}`)), true},
	} {
		t.Run(name, func(t *testing.T) {
			req := answerRequest(tc.schema, weatherTool)
			req.Knowledge = &plexon.KnowledgeAsk{Query: "q"}
			if tc.format {
				asFormat(req.ResponseFormat)
			}
			good := answerCall("call_2", `{"ok":true}`)

			// The loop.
			c, fs := newClient(t, companyKey)
			fs.On("POST /api/v1/chat", fakeserver.JSON(200, tc.reply), fakeserver.JSON(200, good))
			loopReq := req
			loopReq.MaxRepairCalls = 1
			if _, err := c.Account("a").Chat(context.Background(), loopReq); err != nil && !errors.Is(err, plexon.ErrSchemaMismatch) {
				t.Fatal(err)
			}
			sent := fs.Requests()
			if len(sent) != 2 {
				t.Fatalf("%d requests, want 2", len(sent))
			}

			// By hand.
			c2, fs2 := newClient(t, companyKey)
			fs2.On("POST /api/v1/chat", fakeserver.JSON(200, tc.reply), fakeserver.JSON(200, good))
			_, err := c2.Account("a").Chat(context.Background(), req)
			var se *plexon.SchemaError
			if !errors.As(err, &se) {
				t.Fatalf("err = %v", err)
			}
			repair := se.RepairRequest(req)
			if repair.Knowledge != nil || req.Knowledge == nil {
				t.Errorf("knowledge: repair %+v, caller %+v", repair.Knowledge, req.Knowledge)
			}
			if _, err := c2.Account("a").Chat(context.Background(), repair); err != nil && !errors.Is(err, plexon.ErrSchemaMismatch) {
				t.Fatal(err)
			}
			byHand := fs2.Requests()
			if got, want := string(byHand[1].Body), string(sent[1].Body); got != want {
				t.Errorf("by hand:\n got %s\nwant %s", got, want)
			}
			if got, want := string(byHand[0].Body), string(sent[0].Body); got != want {
				t.Errorf("first bodies differ:\n got %s\nwant %s", got, want)
			}
		})
	}
}

// One format shared by many calls at once, plain and streamed, with repairs,
// is safe (run with -race).
func TestAnswerToolFormatSharedByConcurrentCalls(t *testing.T) {
	c, fs := newClient(t, companyKey)
	fs.On("POST /api/v1/chat", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Stream   bool             `json:"stream"`
			Messages []plexon.Message `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		args := `{"ok":"no"}`
		if len(body.Messages) > 1 {
			args = `{"ok":true}`
		}
		if body.Stream {
			streamed(piece("call_1", "submit_answer", args))(w, r)
			return
		}
		fakeserver.JSON(200, answerCall("call_1", args))(w, r)
	})
	acct := c.Account("a")
	f := plexon.JSONSchema("answer", answerSchema)
	tools := []plexon.Tool{weatherTool}
	var wg sync.WaitGroup
	for i := range 16 {
		wg.Go(func() {
			req := plexon.ChatRequest{Messages: []plexon.Message{plexon.UserText("x")}, ResponseFormat: f, MaxRepairCalls: 1}
			if i%3 == 0 {
				req.Tools, req.ToolChoice = tools, plexon.ToolChoiceNone
			}
			var resp *plexon.ChatResponse
			var err error
			if i%2 == 0 {
				resp, err = acct.Chat(context.Background(), req)
			} else {
				s, serr := acct.ChatStream(context.Background(), req)
				if serr != nil {
					t.Errorf("call %d: %v", i, serr)
					return
				}
				resp, err = s.Collect()
			}
			if err != nil || resp.Response != `{"ok":true}` || len(resp.Repairs) != 1 {
				t.Errorf("call %d: %v, %+v", i, err, resp)
			}
		})
	}
	wg.Wait()
	if n := len(fs.Requests()); n != 32 {
		t.Errorf("%d requests, want 32", n)
	}
	if len(tools) != 1 || cap(tools) != 1 {
		t.Errorf("the shared tools changed: %+v", tools)
	}
}

// The full loop of the contract's section 6, run as a caller runs it: the
// caller's tool is called, its result goes back, the answer comes as an
// answer call, and the next user turn follows. Every body is the one
// testdata/answertool/loop.json holds, and the answer call is never in a
// history.
func TestAnswerToolFullLoop(t *testing.T) {
	vs := loadExchanges(t)["loop.json"]
	if len(vs) != 3 {
		t.Fatalf("loop.json holds %d vectors, want 3", len(vs))
	}
	c, fs := newClient(t, companyKey)
	for _, v := range vs {
		fs.On("POST /api/v1/chat", fakeserver.JSON(200, v.Replies[0]))
	}
	acct := c.Account("a")
	base := vs[0].Request.chatRequest()
	history := slices.Clone(base.Messages)

	turn := func(i int) *plexon.ChatResponse {
		t.Helper()
		req := base
		req.Messages = history
		resp, err := acct.Chat(context.Background(), req)
		if err != nil {
			t.Fatalf("turn %d: %v", i, err)
		}
		for _, tc := range resp.ToolCalls {
			if tc.Function.Name == plexon.AnswerToolName {
				t.Errorf("turn %d: the answer call is in ToolCalls", i)
			}
		}
		history = append(history, resp.Message())
		return resp
	}
	r1 := turn(1)
	if len(r1.ToolCalls) != 1 {
		t.Fatalf("turn 1 called %+v", r1.ToolCalls)
	}
	history = append(history, plexon.ToolResult(r1.ToolCalls[0], "18C and sunny"))
	r2 := turn(2)
	if r2.Response != `{"wear":"a light shirt"}` || len(r2.ToolCalls) != 0 {
		t.Fatalf("turn 2 = %q, %+v", r2.Response, r2.ToolCalls)
	}
	history = append(history, plexon.UserText("And tomorrow?"))
	r3 := turn(3)
	if r3.Response != `{"wear":"a jacket"}` {
		t.Errorf("turn 3 = %q", r3.Response)
	}
	sent := fs.Requests()
	if len(sent) != 3 {
		t.Fatalf("%d requests, want 3", len(sent))
	}
	for i, v := range vs {
		if got := string(sent[i].Body); got != v.Wires[0] {
			t.Errorf("turn %d body:\n got %s\nwant %s", i+1, got, v.Wires[0])
		}
	}
	for _, m := range history {
		for _, tc := range m.ToolCalls {
			if tc.Function.Name == plexon.AnswerToolName {
				t.Errorf("the answer call entered the history: %+v", m)
			}
		}
	}
}

// heldUsage is a stream's usage event from a model that holds a format as it
// writes: the same event carries context_window and format_held.
const heldUsage = `data:{"type":"usage","usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15},"context_window":200000,"format_held":true}`

// The held form of B4 on a hand-built miss: a response that says FormatHeld,
// on a request that goes out as the answer tool with an unwrapped schema,
// gets a repair sent as response_format with no tools, SkipCheck included.
// Anything else keeps today's form. The caller's ResponseFormat (its Delivery
// still the zero value) and Tools are never changed.
func TestRepairRequestHeldForm(t *testing.T) {
	problems := []plexon.SchemaProblem{{Path: "/ok", Keyword: "type", Message: "expected boolean, got string"}}
	wantMessages := `[{"role":"user","content":"x"},{"role":"assistant","content":"{\"ok\":\"yes\"}"},{"role":"user","content":"Your previous answer did not match the required JSON schema. Problems: /ok: expected boolean, got string. Answer again with the JSON document only: no Markdown code fence and no other text."}]`
	arr := json.RawMessage(`{"type":"array","items":{"type":"string"}}`)
	for name, tc := range map[string]struct {
		schema    json.RawMessage
		skipCheck bool
		delivery  plexon.Delivery
		held      bool // the response that missed says FormatHeld
		wantHeld  bool
	}{
		"held under auto":                {answerSchema, false, plexon.DeliveryAuto, true, true},
		"held, with SkipCheck":           {answerSchema, true, plexon.DeliveryAuto, true, true},
		"held under the tool delivery":   {answerSchema, false, plexon.DeliveryTool, true, true},
		"not held":                       {answerSchema, false, plexon.DeliveryAuto, false, false},
		"held but wrapped":               {arr, false, plexon.DeliveryAuto, true, false},
		"held under the format delivery": {answerSchema, false, plexon.DeliveryFormat, true, false},
	} {
		t.Run(name, func(t *testing.T) {
			tools := make([]plexon.Tool, 1, 4)
			tools[0] = weatherTool
			f := &plexon.ResponseFormat{Name: "answer", Schema: tc.schema, Strict: true, SkipCheck: tc.skipCheck, Delivery: tc.delivery}
			req := plexon.ChatRequest{
				Messages:       []plexon.Message{plexon.UserText("x")},
				Instructions:   "Be brief.",
				Tools:          tools,
				ToolChoice:     plexon.ToolChoiceAuto,
				Knowledge:      &plexon.KnowledgeAsk{},
				ResponseFormat: f,
			}
			se := &plexon.SchemaError{Response: &plexon.ChatResponse{Response: `{"ok":"yes"}`, FormatHeld: tc.held}, Problems: problems}
			repair := se.RepairRequest(req)

			// The caller's request is as it was.
			if req.ResponseFormat != f || f.Delivery != tc.delivery || f.Name != "answer" || !f.Strict || f.SkipCheck != tc.skipCheck || !reflect.DeepEqual(f.Schema, tc.schema) {
				t.Errorf("the caller's format changed: %+v", f)
			}
			if len(req.Tools) != 1 || cap(req.Tools) != 4 || !reflect.DeepEqual(req.Tools[0], weatherTool) || !reflect.DeepEqual(tools[:2][1], plexon.Tool{}) {
				t.Errorf("the caller's tools changed: %+v", tools[:2])
			}
			if len(req.Messages) != 1 || req.ToolChoice != plexon.ToolChoiceAuto || req.Knowledge == nil {
				t.Errorf("the caller's request changed: %+v", req)
			}

			// The repair.
			if b, _ := json.Marshal(repair.Messages); string(b) != wantMessages {
				t.Errorf("messages\n got %s\nwant %s", b, wantMessages)
			}
			if repair.Knowledge != nil || repair.Instructions != "Be brief." {
				t.Errorf("knowledge %+v, instructions %q", repair.Knowledge, repair.Instructions)
			}
			if !tc.wantHeld {
				if repair.ResponseFormat != f || !reflect.DeepEqual(repair.Tools, req.Tools) || repair.ToolChoice != plexon.ToolChoiceAuto {
					t.Errorf("today's form changed: format %+v, tools %+v, tool_choice %q", repair.ResponseFormat, repair.Tools, repair.ToolChoice)
				}
				return
			}
			g := repair.ResponseFormat
			if g == nil || g == f || g.Delivery != plexon.DeliveryFormat || g.Name != f.Name || g.Strict != f.Strict || g.SkipCheck != f.SkipCheck || !reflect.DeepEqual(g.Schema, f.Schema) {
				t.Errorf("held format = %+v", g)
			}
			if repair.Tools != nil || repair.ToolChoice != "" {
				t.Errorf("held repair kept tools %+v, tool_choice %q", repair.Tools, repair.ToolChoice)
			}

			// On the wire: the format delivery, the caller's instructions alone.
			c, fs := newClient(t, companyKey)
			fs.On("POST /api/v1/chat", fakeserver.JSON(200, held(plainAnswer(`{"ok":true}`))))
			resp, err := c.Account("a").Chat(context.Background(), repair)
			if err != nil || resp.Response != `{"ok":true}` || !resp.FormatHeld {
				t.Fatalf("resp %+v, err %v", resp, err)
			}
			want := `{"flags":{"mode":"ask"},"messages":` + wantMessages + `,"provider":{"name":"plexon","model":"plexon-1.0"},"custom_system_prompts":"Be brief.","response_format":{"type":"json_schema","json_schema":{"name":"answer","schema":{"type":"object","properties":{"ok":{"type":"boolean"}},"required":["ok"]},"strict":true}}}`
			if got := string(fs.Requests()[0].Body); got != want {
				t.Errorf("body\n got %s\nwant %s", got, want)
			}
		})
	}
}

// A stream whose usage event says format_held carries it on Response and
// after Collect, and Collect repairs it in the held form.
func TestCollectRepairsAHeldStreamInTheHeldForm(t *testing.T) {
	req := answerRequest(answerSchema, weatherTool)
	req.MaxRepairCalls = 1
	s, fs := openAnswerStream(t, req,
		fakeserver.Stream(piece("call_1", "submit_answer", `{"ok":"yes"}`), heldUsage, streamMetered, streamDone),
		fakeserver.JSON(200, held(plainAnswer(`{"ok":true}`))))
	var sawHeld bool
	readEvents(t, s, func(ev plexon.ChatEvent, resp *plexon.ChatResponse) {
		if ev.Type == plexon.ChatUsage {
			sawHeld = resp.FormatHeld && resp.ContextWindow == 200000
		}
	})
	if !sawHeld {
		t.Error("Response() after the usage event does not say FormatHeld")
	}
	resp, err := s.Collect()
	if err != nil || resp.Response != `{"ok":true}` || !resp.FormatHeld || len(resp.Repairs) != 1 {
		t.Fatalf("resp %+v, err %v", resp, err)
	}
	if first := resp.Repairs[0].Response; !first.FormatHeld || first.ContextWindow != 200000 || first.Response != `{"ok":"yes"}` {
		t.Errorf("the streamed answer: %+v", first)
	}
	sent := fs.Requests()
	if len(sent) != 2 {
		t.Fatalf("%d requests, want 2", len(sent))
	}
	want := `{"flags":{"mode":"ask"},"messages":[{"role":"user","content":"x"},{"role":"assistant","content":"{\"ok\":\"yes\"}"},{"role":"user","content":"Your previous answer did not match the required JSON schema. Problems: /ok: expected boolean, got string. Answer again with the JSON document only: no Markdown code fence and no other text."}],"provider":{"name":"plexon","model":"plexon-1.0"},"response_format":{"type":"json_schema","json_schema":{"name":"answer","schema":{"type":"object","properties":{"ok":{"type":"boolean"}},"required":["ok"]},"strict":true}}}`
	if got := string(sent[1].Body); got != want {
		t.Errorf("repair body\n got %s\nwant %s", got, want)
	}
}

// One format shared by many calls at once, each repaired in the held form,
// plain and streamed, is safe (run with -race), and the shared format and
// tools keep their values.
func TestHeldRepairSharedByConcurrentCalls(t *testing.T) {
	c, fs := newClient(t, companyKey)
	fs.On("POST /api/v1/chat", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Stream   bool             `json:"stream"`
			Messages []plexon.Message `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		switch {
		case len(body.Messages) > 1:
			fakeserver.JSON(200, held(plainAnswer(`{"ok":true}`)))(w, r)
		case body.Stream:
			fakeserver.Stream(piece("call_1", "submit_answer", `{"ok":"no"}`), heldUsage, streamMetered, streamDone)(w, r)
		default:
			fakeserver.JSON(200, held(answerCall("call_1", `{"ok":"no"}`)))(w, r)
		}
	})
	acct := c.Account("a")
	f := plexon.JSONSchema("answer", answerSchema)
	tools := []plexon.Tool{weatherTool}
	var wg sync.WaitGroup
	for i := range 16 {
		wg.Go(func() {
			req := plexon.ChatRequest{Messages: []plexon.Message{plexon.UserText("x")}, ResponseFormat: f, MaxRepairCalls: 1}
			if i%3 == 0 {
				req.Tools = tools
			}
			var resp *plexon.ChatResponse
			var err error
			if i%2 == 0 {
				resp, err = acct.Chat(context.Background(), req)
			} else {
				s, serr := acct.ChatStream(context.Background(), req)
				if serr != nil {
					t.Errorf("call %d: %v", i, serr)
					return
				}
				resp, err = s.Collect()
			}
			if err != nil || resp.Response != `{"ok":true}` || len(resp.Repairs) != 1 || !resp.FormatHeld {
				t.Errorf("call %d: %v, %+v", i, err, resp)
			}
		})
	}
	wg.Wait()
	if n := len(fs.Requests()); n != 32 {
		t.Errorf("%d requests, want 32", n)
	}
	if f.Delivery != plexon.DeliveryAuto || len(tools) != 1 || cap(tools) != 1 {
		t.Errorf("the shared format or tools changed: %+v, %+v", f, tools)
	}
}
