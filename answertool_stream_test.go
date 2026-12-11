package plexon_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/hellenic-development/plexon-go"
	"github.com/hellenic-development/plexon-go/internal/fakeserver"
)

// The rules of a stream sent with the answer tool (Plan 83's contract, 5.1):
// the answer call's pieces are the stream's text, content is held back to
// the end, the answer call never shows as a tool call, and Collect reads the
// gathered reply as Chat reads a whole one.

const (
	streamUsage   = `data:{"type":"usage","usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15}}`
	streamMetered = `data:{"type":"metered","metered":{"cost":0,"cost_microcredits":4200,"rate_card":"peak","included_used":0,"included_limit":0,"purchased":0,"pool":99}}`
	streamDone    = `data:[DONE]`
)

// piece is one tool_call event.
func piece(id, name, args string) string {
	b, _ := json.Marshal(map[string]string{"type": "tool_call", "tool_id": id, "name": name, "args": args})
	return "data:" + string(b)
}

// content is one content event.
func content(text string) string {
	b, _ := json.Marshal(map[string]string{"type": "content", "content": text})
	return "data:" + string(b)
}

// streamed is a stream of the lines given, its usage, its charge and its end.
func streamed(lines ...string) http.HandlerFunc {
	return fakeserver.Stream(append(lines, streamUsage, streamMetered, streamDone)...)
}

// seen is what a caller read off a stream.
type seen struct {
	content []string
	pieces  []plexon.ToolCallPiece
}

// readEvents reads s to its end. at, when set, runs after each event with
// the response gathered so far.
func readEvents(t *testing.T, s *plexon.ChatStream, at func(ev plexon.ChatEvent, resp *plexon.ChatResponse)) seen {
	t.Helper()
	var out seen
	for s.Next() {
		ev := s.Event()
		switch ev.Type {
		case plexon.ChatContent:
			out.content = append(out.content, ev.Text)
		case plexon.ChatToolCall:
			out.pieces = append(out.pieces, *ev.ToolCall)
		}
		if at != nil {
			at(ev, s.Response())
		}
	}
	if err := s.Err(); err != nil {
		t.Fatalf("stream: %v", err)
	}
	return out
}

func openAnswerStream(t *testing.T, req plexon.ChatRequest, answers ...http.HandlerFunc) (*plexon.ChatStream, *fakeserver.Server) {
	t.Helper()
	c, fs := newClient(t, companyKey)
	fs.On("POST /api/v1/chat", answers...)
	s, err := c.Account("a").ChatStream(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	return s, fs
}

func answerRequest(schema json.RawMessage, tools ...plexon.Tool) plexon.ChatRequest {
	return plexon.ChatRequest{Messages: []plexon.Message{plexon.UserText("x")}, Tools: tools, ResponseFormat: plexon.JSONSchema("answer", schema)}
}

func messageJSON(t *testing.T, resp *plexon.ChatResponse) string {
	t.Helper()
	b, err := json.Marshal(resp.Message())
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// The answer call's pieces are delivered as content as they arrive. Content
// the model wrote beside the call is held back and, with an answer call and
// no other, never delivered. A piece with no id joins the answer call that
// is open.
func TestStreamAnswerPiecesAreTheText(t *testing.T) {
	s, fs := openAnswerStream(t, answerRequest(answerSchema), streamed(
		content("Sure, here it is."),
		piece("call_1", "submit_answer", `{"ok"`),
		piece("", "", `:true}`),
	))
	var during []string
	got := readEvents(t, s, func(ev plexon.ChatEvent, resp *plexon.ChatResponse) {
		if len(resp.ToolCalls) != 0 {
			t.Errorf("Response().ToolCalls during the stream = %+v", resp.ToolCalls)
		}
		during = append(during, resp.Response)
	})
	if want := []string{`{"ok"`, `:true}`}; !reflect.DeepEqual(got.content, want) {
		t.Errorf("content events = %q, want %q", got.content, want)
	}
	if len(got.pieces) != 0 {
		t.Errorf("tool call events = %+v, want none for the answer call", got.pieces)
	}
	if len(during) == 0 || during[0] != `{"ok"` {
		t.Errorf("Response() during the stream = %q", during)
	}
	if r := s.Response(); r.Response != `{"ok":true}` || len(r.ToolCalls) != 0 {
		t.Errorf("Response() at the end = %q, %+v", r.Response, r.ToolCalls)
	}
	resp, err := s.Collect()
	if err != nil {
		t.Fatal(err)
	}
	if resp.Response != `{"ok":true}` || len(resp.ToolCalls) != 0 || len(resp.Repairs) != 0 {
		t.Errorf("collect = %q, %+v, %d repairs", resp.Response, resp.ToolCalls, len(resp.Repairs))
	}
	if got := messageJSON(t, resp); got != `{"role":"assistant","content":"{\"ok\":true}"}` {
		t.Errorf("message = %s", got)
	}
	if n := len(fs.Requests()); n != 1 {
		t.Errorf("%d requests, want 1", n)
	}
}

// The pieces of a second answer call are discarded, a piece with no id after
// it included.
func TestStreamDiscardsALaterAnswerCall(t *testing.T) {
	s, _ := openAnswerStream(t, answerRequest(answerSchema), streamed(
		piece("call_1", "submit_answer", `{"ok":true}`),
		piece("call_2", "submit_answer", `{"ok":`),
		piece("", "", `false}`),
	))
	got := readEvents(t, s, nil)
	if want := []string{`{"ok":true}`}; !reflect.DeepEqual(got.content, want) || len(got.pieces) != 0 {
		t.Errorf("content %q, pieces %+v", got.content, got.pieces)
	}
	resp, err := s.Collect()
	if err != nil || resp.Response != `{"ok":true}` || len(resp.ToolCalls) != 0 {
		t.Errorf("collect = %q, %+v, %v", resp.Response, resp.ToolCalls, err)
	}
}

// With the wrapper the pieces are gathered silently and the unwrapped answer
// is delivered once, at the end. Response() is the arguments as gathered.
func TestStreamWrappedAnswerIsDeliveredAtTheEnd(t *testing.T) {
	arr := json.RawMessage(`{"type":"array","items":{"type":"string"}}`)
	s, fs := openAnswerStream(t, answerRequest(arr), streamed(
		piece("call_1", "submit_answer", `{"answer":`),
		piece("call_1", "submit_answer", ` ["a","b"]}`),
	))
	got := readEvents(t, s, nil)
	if want := []string{`["a","b"]`}; !reflect.DeepEqual(got.content, want) || len(got.pieces) != 0 {
		t.Errorf("content %q, pieces %+v", got.content, got.pieces)
	}
	if r := s.Response(); r.Response != `{"answer": ["a","b"]}` {
		t.Errorf("Response() = %q", r.Response)
	}
	resp, err := s.Collect()
	if err != nil || resp.Response != `["a","b"]` {
		t.Errorf("collect = %q, %v", resp.Response, err)
	}
	var names []string
	if err := resp.Decode(&names); err != nil || !reflect.DeepEqual(names, []string{"a", "b"}) {
		t.Errorf("decode = %q, %v", names, err)
	}
	if !strings.Contains(string(fs.Last().Body), `"inputSchema":{"type":"object","required":["answer"]`) {
		t.Errorf("the wrapper was not sent: %s", fs.Last().Body)
	}
}

// When a tool of the caller's is called first, a later answer call is
// gathered silently; the held text is delivered at the end, marker cut, and
// Collect returns the caller's call alone.
func TestStreamCallerToolFirst(t *testing.T) {
	s, _ := openAnswerStream(t, answerRequest(answerSchema, weatherTool), streamed(
		content("<final>true</final>Let me "),
		content("check."),
		piece("call_w", "get_weather", `{"city":`),
		piece("call_w", "get_weather", `"Athens"}`),
		piece("call_1", "submit_answer", `{"ok":true}`),
	))
	got := readEvents(t, s, func(ev plexon.ChatEvent, resp *plexon.ChatResponse) {
		for _, c := range resp.ToolCalls {
			if c.Function.Name == plexon.AnswerToolName {
				t.Errorf("Response().ToolCalls holds the answer call: %+v", resp.ToolCalls)
			}
		}
	})
	if want := []string{"Let me check."}; !reflect.DeepEqual(got.content, want) {
		t.Errorf("content events = %q, want %q", got.content, want)
	}
	if len(got.pieces) != 2 || got.pieces[0].Name != "get_weather" || got.pieces[1].Args != `"Athens"}` {
		t.Errorf("tool call events = %+v", got.pieces)
	}
	r := s.Response()
	if r.Response != "Let me check." || len(r.ToolCalls) != 1 || r.ToolCalls[0].Function.Arguments != `{"city":"Athens"}` {
		t.Errorf("Response() = %q, %+v", r.Response, r.ToolCalls)
	}
	resp, err := s.Collect()
	if err != nil {
		t.Fatal(err)
	}
	if resp.Response != "Let me check." || len(resp.ToolCalls) != 1 || resp.ToolCalls[0].ID != "call_w" {
		t.Errorf("collect = %q, %+v", resp.Response, resp.ToolCalls)
	}
	want := `{"role":"assistant","content":"Let me check.","tool_calls":[{"id":"call_w","type":"function","function":{"name":"get_weather","arguments":"{\"city\":\"Athens\"}"}}]}`
	if got := messageJSON(t, resp); got != want {
		t.Errorf("message\n got %s\nwant %s", got, want)
	}
}

// An answer call that came before a tool of the caller's was delivered as it
// arrived; the reply is still the caller's call, and the answer is dropped.
func TestStreamAnswerBeforeACallerTool(t *testing.T) {
	s, _ := openAnswerStream(t, answerRequest(answerSchema, weatherTool), streamed(
		piece("call_1", "submit_answer", `{"ok":true}`),
		piece("call_w", "get_weather", `{}`),
	))
	got := readEvents(t, s, nil)
	if want := []string{`{"ok":true}`}; !reflect.DeepEqual(got.content, want) || len(got.pieces) != 1 {
		t.Errorf("content %q, pieces %+v", got.content, got.pieces)
	}
	if r := s.Response(); r.Response != "" || len(r.ToolCalls) != 1 {
		t.Errorf("Response() = %q, %+v", r.Response, r.ToolCalls)
	}
	resp, err := s.Collect()
	if err != nil || resp.Response != "" || len(resp.ToolCalls) != 1 || resp.ToolCalls[0].Function.Name != "get_weather" {
		t.Errorf("collect = %q, %+v, %v", resp.Response, resp.ToolCalls, err)
	}
}

// With no call at all the text is held back and delivered once at the end,
// marker cut; Collect reads it as the answer.
func TestStreamWithNoCallHoldsTheText(t *testing.T) {
	s, _ := openAnswerStream(t, answerRequest(answerSchema), streamed(
		content("<final>true</final>\n"),
		content("```json\n{\"ok\":"),
		content("true}\n```"),
	))
	var during []string
	got := readEvents(t, s, func(_ plexon.ChatEvent, resp *plexon.ChatResponse) { during = append(during, resp.Response) })
	want := "```json\n{\"ok\":true}\n```"
	if !reflect.DeepEqual(got.content, []string{want}) {
		t.Errorf("content events = %q", got.content)
	}
	// The usage and charge events arrive before the end, the held text
	// already whole.
	if !reflect.DeepEqual(during, []string{want, want, want}) {
		t.Errorf("Response() at each event = %q", during)
	}
	resp, err := s.Collect()
	if err != nil || resp.Response != `{"ok":true}` {
		t.Errorf("collect = %q, %v", resp.Response, err)
	}
}

// A stream answered as one whole body is read at once: its answer is queued
// as one content event, the answer call is never a tool call, and Collect
// reads it as Chat does.
func TestStreamWholeBodyAnswer(t *testing.T) {
	for name, tc := range map[string]struct {
		schema   json.RawMessage
		args     string
		text     string
		response string
	}{
		"an answer call": {answerSchema, `{"ok":true}`, "Done.", `{"ok":true}`},
		"a wrapped call": {json.RawMessage(`{"type":"array"}`), `{"answer":[1]}`, "", `[1]`},
	} {
		t.Run(name, func(t *testing.T) {
			b, _ := json.Marshal(tc.args)
			text, _ := json.Marshal(tc.text)
			body := `{"success":true,"response":` + string(text) + `,"tool_calls":[{"id":"call_1","type":"function","function":{"name":"submit_answer","arguments":` + string(b) + `}}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`
			s, _ := openAnswerStream(t, answerRequest(tc.schema), fakeserver.JSON(200, body))
			got := readEvents(t, s, nil)
			if !reflect.DeepEqual(got.content, []string{tc.response}) || len(got.pieces) != 0 {
				t.Errorf("content %q, pieces %+v", got.content, got.pieces)
			}
			if r := s.Response(); len(r.ToolCalls) != 0 {
				t.Errorf("Response().ToolCalls = %+v", r.ToolCalls)
			}
			resp, err := s.Collect()
			if err != nil || resp.Response != tc.response || len(resp.ToolCalls) != 0 {
				t.Errorf("collect = %q, %+v, %v", resp.Response, resp.ToolCalls, err)
			}
		})
	}
}

// Collect repairs a miss with plain calls, under the request's count: the
// repair request is the tool form, sent without "stream".
func TestCollectRepairsWithPlainCalls(t *testing.T) {
	req := answerRequest(answerSchema)
	req.MaxRepairCalls = 2
	s, fs := openAnswerStream(t, req,
		streamed(piece("call_1", "submit_answer", `{"ok":"yes"}`)),
		fakeserver.JSON(200, `{"success":true,"response":"","tool_calls":[{"id":"call_2","type":"function","function":{"name":"submit_answer","arguments":"{\"ok\":true}"}}]}`))
	resp, err := s.Collect()
	if err != nil {
		t.Fatal(err)
	}
	if resp.Response != `{"ok":true}` || len(resp.Repairs) != 1 {
		t.Fatalf("collect = %q, %d repairs", resp.Response, len(resp.Repairs))
	}
	first := resp.Repairs[0]
	if first.Response.Response != `{"ok":"yes"}` || first.Response.Usage == nil || first.Response.Usage.TotalTokens != 15 || len(first.Response.Repairs) != 0 {
		t.Errorf("the first attempt = %+v", first.Response)
	}
	if want := []plexon.SchemaProblem{{Path: "/ok", Keyword: "type", Message: "expected boolean, got string"}}; !reflect.DeepEqual(first.Problems, want) {
		t.Errorf("the first attempt's problems = %+v", first.Problems)
	}
	sent := fs.Requests()
	if len(sent) != 2 {
		t.Fatalf("%d requests, want 2", len(sent))
	}
	want := `{"flags":{"mode":"ask"},"messages":[{"role":"user","content":"x"},{"role":"assistant","tool_calls":[{"id":"call_1","type":"function","function":{"name":"submit_answer","arguments":"{\"ok\":\"yes\"}"}}]},{"role":"tool","content":"Your previous answer did not match the required JSON schema. Problems: /ok: expected boolean, got string. Call submit_answer again with the corrected answer.","name":"submit_answer","tool_call_id":"call_1"}],"provider":{"name":"plexon","model":"plexon-1.0"},"custom_system_prompts":"Hand in your final answer by calling the submit_answer tool, with the whole answer as its arguments. Never write the final answer as text.","mcp_tools":[{"name":"submit_answer","description":"Submits your final answer. Call it once, with the whole answer as its arguments.","inputSchema":{"type":"object","properties":{"ok":{"type":"boolean"}},"required":["ok"]}}],"tool_choice":"submit_answer"}`
	if got := string(sent[1].Body); got != want {
		t.Errorf("repair body:\n got %s\nwant %s", got, want)
	}
	if !strings.Contains(string(sent[0].Body), `"stream":true`) {
		t.Errorf("the first call was not a stream: %s", sent[0].Body)
	}
}

// Collect keeps its verdict: a second Collect sends nothing and answers the
// same response and the same error as the first.
func TestCollectTwiceSendsNothingMore(t *testing.T) {
	req := answerRequest(answerSchema)
	req.MaxRepairCalls = 1
	s, fs := openAnswerStream(t, req,
		streamed(piece("call_1", "submit_answer", `{"ok":"yes"}`)),
		fakeserver.JSON(200, answerCall("call_2", `{"ok":"no"}`)),
		fakeserver.JSON(200, answerCall("call_3", `{"ok":true}`)))
	resp1, err1 := s.Collect()
	if !errors.Is(err1, plexon.ErrSchemaMismatch) || resp1 == nil || len(resp1.Repairs) != 1 {
		t.Fatalf("first collect = %+v, %v", resp1, err1)
	}
	resp2, err2 := s.Collect()
	if resp2 != resp1 || err2 != err1 {
		t.Errorf("second collect = %p, %v; want %p, %v", resp2, err2, resp1, err1)
	}
	if n := len(fs.Requests()); n != 2 {
		t.Errorf("%d requests, want 2", n)
	}
}

// A stream opened with repair calls keeps its own copy of the messages: a
// caller who changes the slice before Collect does not change the repair.
func TestCollectRepairKeepsTheMessagesAsOpened(t *testing.T) {
	msgs := []plexon.Message{plexon.UserText("x")}
	req := plexon.ChatRequest{Messages: msgs, ResponseFormat: plexon.JSONSchema("answer", answerSchema), MaxRepairCalls: 1}
	s, fs := openAnswerStream(t, req,
		streamed(piece("call_1", "submit_answer", `{"ok":"yes"}`)),
		fakeserver.JSON(200, answerCall("call_2", `{"ok":true}`)))
	msgs[0] = plexon.UserText("changed")
	if _, err := s.Collect(); err != nil {
		t.Fatal(err)
	}
	sent := fs.Requests()
	if len(sent) != 2 {
		t.Fatalf("%d requests, want 2", len(sent))
	}
	if body := string(sent[1].Body); !strings.HasPrefix(body, `{"flags":{"mode":"ask"},"messages":[{"role":"user","content":"x"},`) {
		t.Errorf("the repair holds the changed messages: %s", body)
	}
}

// A stream that failed, or was closed before its end, is never repaired.
func TestCollectNeverRepairsAStreamThatDidNotEnd(t *testing.T) {
	req := answerRequest(answerSchema)
	req.MaxRepairCalls = 3
	t.Run("cut", func(t *testing.T) {
		s, fs := openAnswerStream(t, req, fakeserver.Stream(piece("call_1", "submit_answer", `{"ok":"yes"}`)))
		resp, err := s.Collect()
		if !errors.Is(err, plexon.ErrStreamCut) || errors.Is(err, plexon.ErrSchemaMismatch) {
			t.Errorf("err = %v, want the cut alone", err)
		}
		if resp == nil || resp.Response != `{"ok":"yes"}` || len(resp.ToolCalls) != 0 {
			t.Errorf("response = %+v", resp)
		}
		if n := len(fs.Requests()); n != 1 {
			t.Errorf("%d requests, want 1", n)
		}
	})
	t.Run("closed early", func(t *testing.T) {
		s, fs := openAnswerStream(t, req, streamed(piece("call_1", "submit_answer", `{"ok":"yes"}`)))
		if !s.Next() {
			t.Fatal("no event")
		}
		s.Close()
		resp, err := s.Collect()
		if err != nil || resp.Response != `{"ok":"yes"}` {
			t.Errorf("collect = %q, %v", resp.Response, err)
		}
		if n := len(fs.Requests()); n != 1 {
			t.Errorf("%d requests, want 1", n)
		}
	})
}

// A stream with the format delivery is untouched: a tool call named
// submit_answer is a tool of the caller's, and content arrives as it comes.
func TestStreamFormatDeliveryIsUntouched(t *testing.T) {
	f := plexon.JSONSchema("answer", answerSchema)
	f.Delivery = plexon.DeliveryFormat
	own := plexon.Tool{Name: plexon.AnswerToolName, Description: "mine", InputSchema: json.RawMessage(`{"type":"object"}`)}
	req := plexon.ChatRequest{Messages: []plexon.Message{plexon.UserText("x")}, Tools: []plexon.Tool{own}, ResponseFormat: f}
	s, _ := openAnswerStream(t, req, streamed(content("{\"ok\""), content(":true}"), piece("call_s", "submit_answer", `{}`)))
	got := readEvents(t, s, nil)
	if want := []string{`{"ok"`, `:true}`}; !reflect.DeepEqual(got.content, want) || len(got.pieces) != 1 {
		t.Errorf("content %q, pieces %+v", got.content, got.pieces)
	}
	resp, err := s.Collect()
	if err != nil || resp.Response != `{"ok":true}` || len(resp.ToolCalls) != 1 || resp.ToolCalls[0].Function.Name != plexon.AnswerToolName {
		t.Errorf("collect = %q, %+v, %v", resp.Response, resp.ToolCalls, err)
	}
}
