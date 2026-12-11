package plexon_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"slices"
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

// RepairRequest answers the request the loop sends, byte for byte, in the
// form the answer came in.
func TestRepairRequestIsTheLoopsRequest(t *testing.T) {
	arr := json.RawMessage(`{"type":"array","items":{"type":"string"}}`)
	for name, tc := range map[string]struct {
		schema json.RawMessage
		reply  string
		format bool
	}{
		"the text form":              {answerSchema, plainAnswer("It is fine."), false},
		"the tool form":              {answerSchema, answerCall("call_1", `{"ok":"yes"}`), false},
		"the tool form, unwrapped":   {arr, answerCall("call_1", `{"answer":[1]}`), false},
		"the text form, with format": {answerSchema, plainAnswer("```json\n{\"ok\":1}\n```"), true},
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
