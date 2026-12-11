package plexon_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/hellenic-development/plexon-go"
	"github.com/hellenic-development/plexon-go/internal/fakeserver"
)

// The tests of the library's own check of a JSON answer: the compile before
// sending, the check after the answer, the repair request and the check of a
// tool call's arguments.

// orderSchema is the README's schema, kept raw so its key order reaches the
// wire as written.
var orderSchema = json.RawMessage(`{"type":"object","properties":{"status":{"type":"string"},"eta_days":{"type":"integer"}},"required":["status","eta_days"],"additionalProperties":false}`)

// patternSchema holds a keyword the check refuses.
var patternSchema = json.RawMessage(`{"type":"object","properties":{"code":{"type":"string","pattern":"^[A-Z]+$"}}}`)

const chatUsage = `"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15},"metered":{"cost":0,"cost_microcredits":4200,"rate_card":"peak","included_used":0,"included_limit":0,"purchased":0,"pool":99}`

// plainAnswer is a whole chat answer whose reply is text.
func plainAnswer(text string) string {
	b, _ := json.Marshal(text)
	return `{"success":true,"response":` + string(b) + `,` + chatUsage + `}`
}

// streamedAnswer is a stream whose reply is text, sent in pieces of at most
// five bytes, with usage, a charge and the end.
func streamedAnswer(text string) []string {
	var lines []string
	for len(text) > 0 {
		n := min(5, len(text))
		b, _ := json.Marshal(text[:n])
		lines = append(lines, `data:{"type":"content","content":`+string(b)+`}`)
		text = text[n:]
	}
	return append(lines,
		`data:{"type":"usage","usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15}}`,
		`data:{"type":"metered","metered":{"cost":0,"cost_microcredits":4200,"rate_card":"peak","included_used":0,"included_limit":0,"purchased":0,"pool":99}}`,
		`data:[DONE]`)
}

// asFormat sets f to the format delivery and answers it. A test of the
// response_format wire, or of a text answer as Plan 76 checks it, pins that
// delivery: the default sends the schema as the answer tool.
func asFormat(f *plexon.ResponseFormat) *plexon.ResponseFormat {
	f.Delivery = plexon.DeliveryFormat
	return f
}

func orderRequest(f *plexon.ResponseFormat) plexon.ChatRequest {
	return plexon.ChatRequest{Messages: []plexon.Message{plexon.UserText("Where is order 77?")}, ResponseFormat: f}
}

// chatBoth runs req once as a plain call and once as a stream that is
// collected, each against its own fake, and hands each result to check.
func chatBoth(t *testing.T, req plexon.ChatRequest, text string, check func(t *testing.T, resp *plexon.ChatResponse, err error)) {
	t.Helper()
	t.Run("plain", func(t *testing.T) {
		c, fs := newClient(t, companyKey)
		fs.On("POST /api/v1/chat", fakeserver.JSON(200, plainAnswer(text)))
		resp, err := c.Account("a").Chat(context.Background(), req)
		check(t, resp, err)
	})
	t.Run("stream", func(t *testing.T) {
		c, fs := newClient(t, companyKey)
		fs.On("POST /api/v1/chat", fakeserver.Stream(streamedAnswer(text)...))
		s, err := c.Account("a").ChatStream(context.Background(), req)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := s.Collect()
		check(t, resp, err)
	})
}

func TestErrInvalidResponseFormatText(t *testing.T) {
	if got := plexon.ErrInvalidResponseFormat.Error(); got != "plexon: invalid response format" {
		t.Errorf("text = %q", got)
	}
}

// unencodable is a schema value whose encoding fails.
type unencodable struct{}

func (unencodable) MarshalJSON() ([]byte, error) { return nil, errors.New("no encoding") }

func TestResponseFormatErrorTexts(t *testing.T) {
	_, encErr := json.Marshal(unencodable{})
	for name, tc := range map[string]struct {
		f           *plexon.ResponseFormat
		want        string
		unsupported bool
	}{
		"a bad name":        {plexon.JSONSchema("my answer", orderSchema), `plexon: invalid response format: name "my answer" is not 1 to 64 ASCII letters, digits, _ or -`, false},
		"cannot be encoded": {plexon.JSONSchema("answer", unencodable{}), "plexon: invalid response format: schema does not encode: " + encErr.Error(), false},
		"not an object":     {plexon.JSONSchema("answer", json.RawMessage(`true`)), "plexon: invalid response format: schema is not a JSON object", false},
		"a refused keyword": {plexon.JSONSchema("answer", patternSchema), `plexon: invalid response format: schema keyword "pattern" at /properties/code/pattern is not supported by the check; set SkipCheck to send the schema as written`, true},
		"a malformed keyword": {plexon.JSONSchema("answer", json.RawMessage(`{"type":"object","properties":{"a":{"type":"string","minLength":-1}}}`)),
			`plexon: invalid response format: schema keyword "minLength" at /properties/a/minLength is malformed: must be a non-negative integer; set SkipCheck to send the schema as written`, true},
	} {
		t.Run(name, func(t *testing.T) {
			c, fs := newClient(t, companyKey)
			acct := c.Account("a")
			_, errChat := acct.Chat(context.Background(), orderRequest(tc.f))
			_, errStream := acct.ChatStream(context.Background(), orderRequest(tc.f))
			for _, err := range []error{errChat, errStream} {
				if err == nil || err.Error() != tc.want {
					t.Errorf("err\n got %v\nwant %s", err, tc.want)
				}
				if !errors.Is(err, plexon.ErrInvalidResponseFormat) {
					t.Errorf("%v is not ErrInvalidResponseFormat", err)
				}
				if errors.Is(err, plexon.ErrUnsupportedSchema) != tc.unsupported {
					t.Errorf("errors.Is(%v, ErrUnsupportedSchema) = %v", err, !tc.unsupported)
				}
			}
			if n := len(fs.Requests()); n != 0 {
				t.Errorf("%d requests were sent, want none", n)
			}
		})
	}
}

// With SkipCheck a schema the check cannot read is sent as written, and the
// whole body is what it would be with a schema the check reads.
func TestResponseFormatSkipCheckSendsTheSchema(t *testing.T) {
	c, fs := newClient(t, companyKey)
	fs.On("POST /api/v1/chat", fakeserver.JSON(200, plainAnswer(`{"code":"lower"}`)))
	f := asFormat(plexon.JSONSchema("answer", patternSchema))
	f.SkipCheck = true
	req := plexon.ChatRequest{Messages: []plexon.Message{plexon.UserText("x")}, ResponseFormat: f}
	resp, err := c.Account("a").Chat(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.Response != `{"code":"lower"}` {
		t.Errorf("response = %q", resp.Response)
	}
	want := `{"flags":{"mode":"ask"},"messages":[{"role":"user","content":"x"}],"provider":{"name":"plexon","model":"plexon-1.0"},"response_format":{"type":"json_schema","json_schema":{"name":"answer","schema":` + string(patternSchema) + `,"strict":true}}}`
	if got := string(fs.Last().Body); got != want {
		t.Errorf("body:\n got %s\nwant %s", got, want)
	}
}

// One format used by many calls at once compiles safely (run with -race).
func TestResponseFormatUsedByConcurrentCalls(t *testing.T) {
	c, fs := newClient(t, companyKey)
	fs.On("POST /api/v1/chat", fakeserver.JSON(200, plainAnswer(`{"status":"shipped","eta_days":2}`)))
	acct := c.Account("a")
	f := plexon.JSONSchema("order_status", orderSchema)
	var wg sync.WaitGroup
	for i := range 16 {
		wg.Go(func() {
			if _, err := acct.Chat(context.Background(), orderRequest(f)); err != nil {
				t.Errorf("call %d: %v", i, err)
			}
		})
	}
	wg.Wait()
	if n := len(fs.Requests()); n != 16 {
		t.Errorf("%d requests, want 16", n)
	}
}

// A schema changed after a call is compiled again: the old one is never used
// for the new bytes.
func TestResponseFormatRecompilesAfterTheSchemaChanges(t *testing.T) {
	c, fs := newClient(t, companyKey)
	fs.On("POST /api/v1/chat", fakeserver.JSON(200, plainAnswer(`{"status":"shipped","eta_days":2}`)))
	acct := c.Account("a")
	f := plexon.JSONSchema("order_status", orderSchema)
	if _, err := acct.Chat(context.Background(), orderRequest(f)); err != nil {
		t.Fatal(err)
	}
	f.Schema = patternSchema
	if _, err := acct.Chat(context.Background(), orderRequest(f)); !errors.Is(err, plexon.ErrUnsupportedSchema) {
		t.Fatalf("a refused schema after a good one: err = %v", err)
	}
	if n := len(fs.Requests()); n != 1 {
		t.Fatalf("%d requests, want 1", n)
	}
	f.Schema = json.RawMessage(`{"type":"object","properties":{"status":{"type":"integer"}}}`)
	_, err := acct.Chat(context.Background(), orderRequest(f))
	var se *plexon.SchemaError
	if !errors.As(err, &se) || len(se.Problems) != 1 || se.Problems[0].String() != "/status: expected integer, got string" {
		t.Fatalf("the answer was not checked against the new schema: err = %v", err)
	}
	f.Schema = orderSchema
	if _, err := acct.Chat(context.Background(), orderRequest(f)); err != nil {
		t.Fatalf("back to the first schema: %v", err)
	}
}

// wantServed asserts what a call that was served carries beside its result:
// the usage and the charge.
func wantServed(t *testing.T, resp *plexon.ChatResponse) {
	t.Helper()
	if resp == nil {
		t.Fatal("no response")
	}
	if resp.Usage == nil || resp.Usage.TotalTokens != 15 {
		t.Errorf("usage = %+v", resp.Usage)
	}
	if resp.Metered == nil || resp.Metered.CostMicrocredits != 4200 {
		t.Errorf("metered = %+v", resp.Metered)
	}
}

func TestChatChecksAMatchingDocument(t *testing.T) {
	chatBoth(t, orderRequest(plexon.JSONSchema("order_status", orderSchema)), `{"status":"shipped","eta_days":2}`, func(t *testing.T, resp *plexon.ChatResponse, err error) {
		if err != nil {
			t.Fatal(err)
		}
		wantServed(t, resp)
		var status struct {
			Status  string `json:"status"`
			EtaDays int    `json:"eta_days"`
		}
		if err := resp.Decode(&status); err != nil || status.Status != "shipped" || status.EtaDays != 2 {
			t.Errorf("decoded %+v (%v)", status, err)
		}
		if got := string(resp.Document()); got != `{"status":"shipped","eta_days":2}` {
			t.Errorf("document = %s", got)
		}
	})
}

// A mismatch hands back the response beside the error: the call was served
// and charged.
func TestChatReturnsTheResponseBesideAMismatch(t *testing.T) {
	chatBoth(t, orderRequest(plexon.JSONSchema("order_status", orderSchema)), `{"status":"shipped","eta_days":"2","note":1}`, func(t *testing.T, resp *plexon.ChatResponse, err error) {
		if !errors.Is(err, plexon.ErrSchemaMismatch) {
			t.Fatalf("err = %v, want ErrSchemaMismatch", err)
		}
		if errors.Is(err, plexon.ErrInvalidResponseFormat) || errors.Is(err, plexon.ErrUnsupportedSchema) {
			t.Errorf("a mismatch is a format error: %v", err)
		}
		wantServed(t, resp)
		se, ok := err.(*plexon.SchemaError)
		if !ok {
			t.Fatalf("err is a %T, not a *SchemaError", err)
		}
		if se.Response != resp {
			t.Error("the error's Response is not the response returned")
		}
		want := "plexon: the JSON document does not match its schema: /eta_days: expected integer, got string; /note: property is not allowed"
		if err.Error() != want {
			t.Errorf("text\n got %s\nwant %s", err, want)
		}
		if resp.Response != `{"status":"shipped","eta_days":"2","note":1}` {
			t.Errorf("response = %q", resp.Response)
		}
		wantProblems := []plexon.SchemaProblem{{Path: "/eta_days", Keyword: "type", Message: "expected integer, got string"}, {Path: "/note", Keyword: "additionalProperties", Message: "property is not allowed"}}
		if fmt.Sprint(se.Problems) != fmt.Sprint(wantProblems) {
			t.Errorf("problems = %+v", se.Problems)
		}
	})
}

// The library takes off the marker and one fence, on a plain call and on a
// stream alike, and checks what is left.
func TestChatMendsAFencedAnswer(t *testing.T) {
	for name, text := range map[string]string{
		"a fence":                  "```json\n{\"status\":\"shipped\",\"eta_days\":2}\n```",
		"a marker, then a fence":   "<final>true</final>\n\n```json\n{\"status\":\"shipped\",\"eta_days\":2}\n```\n",
		"the false marker":         "<final>false</final> {\"status\":\"shipped\",\"eta_days\":2}",
		"a fence with no language": "  ```\n{\"status\":\"shipped\",\"eta_days\":2}\n```  ",
	} {
		t.Run(name, func(t *testing.T) {
			chatBoth(t, orderRequest(plexon.JSONSchema("order_status", orderSchema)), text, func(t *testing.T, resp *plexon.ChatResponse, err error) {
				if err != nil {
					t.Fatal(err)
				}
				if resp.Response != `{"status":"shipped","eta_days":2}` {
					t.Errorf("response = %q", resp.Response)
				}
			})
		})
	}
}

func TestChatCallsAnEmptyAnswerAMismatch(t *testing.T) {
	for name, text := range map[string]string{"empty": "", "white space only": " \n\t\r\n "} {
		t.Run(name, func(t *testing.T) {
			chatBoth(t, orderRequest(plexon.JSONSchema("order_status", orderSchema)), text, func(t *testing.T, resp *plexon.ChatResponse, err error) {
				var se *plexon.SchemaError
				if !errors.As(err, &se) {
					t.Fatalf("err = %v", err)
				}
				if len(se.Problems) != 1 || se.Problems[0] != (plexon.SchemaProblem{Message: "empty answer"}) {
					t.Errorf("problems = %+v", se.Problems)
				}
				if err.Error() != "plexon: the JSON document does not match its schema: (root): empty answer" {
					t.Errorf("text = %s", err)
				}
				wantServed(t, resp)
				if resp.Response != "" {
					t.Errorf("response = %q", resp.Response)
				}
			})
		})
	}
}

func TestChatCallsTextThatIsNotJSONAMismatch(t *testing.T) {
	chatBoth(t, orderRequest(plexon.JSONSchema("order_status", orderSchema)), "It shipped yesterday.", func(t *testing.T, resp *plexon.ChatResponse, err error) {
		var se *plexon.SchemaError
		if !errors.As(err, &se) || len(se.Problems) != 1 || se.Problems[0].Message != "not a JSON document" {
			t.Fatalf("err = %v", err)
		}
		if resp.Response != "It shipped yesterday." {
			t.Errorf("response = %q", resp.Response)
		}
	})
}

// Chat and Collect read the answer once: a second marker, or a marker inside
// a fence, stays in the document, which then is not a JSON document. Document,
// Decode and CheckFormat on that response do not read it a second time. The
// document misses its schema too, so the edge mend (which would take it out
// of the markers) is not accepted and the miss names the text as read once.
// The inner document leaves out eta_days on purpose: with a valid one the
// edges mend takes the document out and the answer matches (the vectors
// "edges: two markers before a valid document" and "edges: a marker inside a
// fence before a valid document" in testdata/schemamend/edges.json).
func TestChatReadsTheAnswerOnce(t *testing.T) {
	for name, tc := range map[string]struct{ text, response string }{
		"two markers": {
			"<final>true</final><final>false</final>{\"status\":\"s\"}",
			"<final>false</final>{\"status\":\"s\"}",
		},
		"a marker inside a fence": {
			"```json\n<final>true</final>{\"status\":\"s\"}\n```",
			"<final>true</final>{\"status\":\"s\"}",
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := plexon.JSONSchema("order_status", orderSchema)
			chatBoth(t, orderRequest(f), tc.text, func(t *testing.T, resp *plexon.ChatResponse, err error) {
				var se *plexon.SchemaError
				if !errors.As(err, &se) {
					t.Fatalf("err = %v, want a mismatch", err)
				}
				if want := []plexon.SchemaProblem{{Message: "not a JSON document"}}; !reflect.DeepEqual(se.Problems, want) {
					t.Errorf("problems = %+v", se.Problems)
				}
				wantServed(t, resp)
				if se.Response != resp {
					t.Error("the error's Response is not the response returned")
				}
				if resp.Response != tc.response {
					t.Errorf("response = %q, want %q", resp.Response, tc.response)
				}
				if got := string(resp.Document()); got != resp.Response {
					t.Errorf("document = %q, want the response unchanged", got)
				}
				var v any
				if err := resp.Decode(&v); err == nil {
					t.Errorf("Decode read a second time: %v", v)
				}
				if err := resp.CheckFormat(f); !errors.Is(err, plexon.ErrSchemaMismatch) {
					t.Errorf("CheckFormat read a second time: %v", err)
				}
			})
		})
	}
}

// A response the library did not read (one built by the caller, or a
// stream's Response()) is read by Document: the fence comes off.
func TestDocumentReadsAnUnreadResponse(t *testing.T) {
	text := "<final>true</final>```json\n{\"status\":\"s\",\"eta_days\":1}\n```"
	resp := &plexon.ChatResponse{Response: text}
	if got := string(resp.Document()); got != `{"status":"s","eta_days":1}` {
		t.Errorf("document = %q", got)
	}
	c, fs := newClient(t, companyKey)
	fs.On("POST /api/v1/chat", fakeserver.Stream(streamedAnswer(text)...))
	s, err := c.Account("a").ChatStream(context.Background(), orderRequest(plexon.JSONSchema("order_status", orderSchema)))
	if err != nil {
		t.Fatal(err)
	}
	for s.Next() {
	}
	got := s.Response()
	if got.Response != "```json\n{\"status\":\"s\",\"eta_days\":1}\n```" {
		t.Errorf("Response() = %q", got.Response)
	}
	if d := string(got.Document()); d != `{"status":"s","eta_days":1}` {
		t.Errorf("document of Response() = %q", d)
	}
	if _, err := s.Collect(); err != nil {
		t.Errorf("collect: %v", err)
	}
}

// toolCallAnswer is a whole answer that calls the weather tool, with text.
func toolCallAnswer(text string) string {
	b, _ := json.Marshal(text)
	return `{"success":true,"response":` + string(b) + `,"tool_calls":[{"id":"call_1","type":"function","function":{"name":"get_weather","arguments":"{\"city\":\"Athens\"}"}}],` + chatUsage + `}`
}

func toolCallStream(text string) []string {
	lines := []string{`data:{"type":"tool_call","tool_id":"call_1","name":"get_weather","args":"{\"city\":"}`, `data:{"type":"tool_call","tool_id":"call_1","args":"\"Athens\"}"}`}
	if text != "" {
		b, _ := json.Marshal(text)
		lines = append(lines, `data:{"type":"content","content":`+string(b)+`}`)
	}
	return append(lines, `data:{"type":"usage","usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15}}`, `data:[DONE]`)
}

// With the format delivery, an answer that only calls a tool has no document
// to check. One that calls a tool and also writes text has its text checked.
// (With the answer tool such a reply is never checked: the vectors of
// testdata/answertool hold that case.)
func TestChatChecksToolCallAnswersOnlyWithText(t *testing.T) {
	for name, tc := range map[string]struct {
		text     string
		mismatch bool
	}{
		"no text":          {"", false},
		"white space only": {" \n ", false},
		"text":             {"Let me look that up.", true},
	} {
		t.Run(name, func(t *testing.T) {
			req := orderRequest(asFormat(plexon.JSONSchema("order_status", orderSchema)))
			req.Tools = []plexon.Tool{weatherTool}
			check := func(t *testing.T, resp *plexon.ChatResponse, err error) {
				if len(resp.ToolCalls) != 1 || resp.ToolCalls[0].Function.Arguments != `{"city":"Athens"}` {
					t.Errorf("tool calls = %+v", resp.ToolCalls)
				}
				if got := errors.Is(err, plexon.ErrSchemaMismatch); got != tc.mismatch {
					t.Errorf("err = %v, want a mismatch: %v", err, tc.mismatch)
				}
				if !tc.mismatch && err != nil {
					t.Errorf("err = %v", err)
				}
			}
			t.Run("plain", func(t *testing.T) {
				c, fs := newClient(t, companyKey)
				fs.On("POST /api/v1/chat", fakeserver.JSON(200, toolCallAnswer(tc.text)))
				resp, err := c.Account("a").Chat(context.Background(), req)
				check(t, resp, err)
			})
			t.Run("stream", func(t *testing.T) {
				c, fs := newClient(t, companyKey)
				fs.On("POST /api/v1/chat", fakeserver.Stream(toolCallStream(tc.text)...))
				s, err := c.Account("a").ChatStream(context.Background(), req)
				if err != nil {
					t.Fatal(err)
				}
				resp, err := s.Collect()
				check(t, resp, err)
			})
		})
	}
}

// SkipCheck leaves the answer unchecked, and still mends its text.
func TestChatSkipCheckLeavesTheAnswerUnchecked(t *testing.T) {
	f := plexon.JSONSchema("order_status", orderSchema)
	f.SkipCheck = true
	chatBoth(t, orderRequest(f), "<final>true</final>```json\n{\"status\":7}\n```", func(t *testing.T, resp *plexon.ChatResponse, err error) {
		if err != nil {
			t.Fatal(err)
		}
		if resp.Response != `{"status":7}` {
			t.Errorf("response = %q", resp.Response)
		}
	})
}

// Without a format nothing changes: a reply that is a code block keeps its
// fence.
func TestChatWithoutAFormatKeepsAFence(t *testing.T) {
	text := "```go\nfmt.Println(1)\n```"
	chatBoth(t, plexon.ChatRequest{Messages: []plexon.Message{plexon.UserText("x")}}, "<final>true</final>\n"+text, func(t *testing.T, resp *plexon.ChatResponse, err error) {
		if err != nil {
			t.Fatal(err)
		}
		if resp.Response != text {
			t.Errorf("response = %q", resp.Response)
		}
	})
}

// A stream that fails answers with its own error, unchecked.
func TestChatStreamFailureIsNotChecked(t *testing.T) {
	c, fs := newClient(t, companyKey)
	fs.On("POST /api/v1/chat", fakeserver.Stream(`data:{"type":"content","content":"{\"status\":"}`))
	s, err := c.Account("a").ChatStream(context.Background(), orderRequest(plexon.JSONSchema("order_status", orderSchema)))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := s.Collect()
	if !errors.Is(err, plexon.ErrStreamCut) || errors.Is(err, plexon.ErrSchemaMismatch) {
		t.Fatalf("err = %v, want ErrStreamCut alone", err)
	}
	if resp == nil || resp.Response != `{"status":` {
		t.Errorf("response = %+v", resp)
	}
}

// The events of a stream are delivered as they arrive, and Response() stays
// the text as gathered; Collect mends and checks.
func TestChatStreamEventsAreUnchecked(t *testing.T) {
	c, fs := newClient(t, companyKey)
	text := "```json\n{\"status\":\"shipped\",\"eta_days\":2}\n```"
	fs.On("POST /api/v1/chat", fakeserver.Stream(streamedAnswer(text)...))
	s, err := c.Account("a").ChatStream(context.Background(), orderRequest(plexon.JSONSchema("order_status", orderSchema)))
	if err != nil {
		t.Fatal(err)
	}
	var got string
	for s.Next() {
		if ev := s.Event(); ev.Type == plexon.ChatContent {
			got += ev.Text
		}
	}
	if got != text || s.Response().Response != text {
		t.Errorf("events %q, Response() %q, want both %q", got, s.Response().Response, text)
	}
	resp, err := s.Collect()
	if err != nil || resp.Response != `{"status":"shipped","eta_days":2}` {
		t.Errorf("collect = %q, %v", resp.Response, err)
	}
}

// Collect reads and checks the document only when the stream ended complete:
// its closing marker was read, or the answer came as one whole body. After a
// stream closed before the whole answer arrived it answers what Response()
// answers, unread and unchecked.
func TestCollectChecksOnlyACompleteStream(t *testing.T) {
	const text = "```json\n{\"status\":1}\n```"
	const wantErr = `plexon: the JSON document does not match its schema: (root): missing required property "eta_days"; /status: expected string, got integer`
	open := func(t *testing.T, answer http.HandlerFunc) *plexon.ChatStream {
		t.Helper()
		c, fs := newClient(t, companyKey)
		fs.On("POST /api/v1/chat", answer)
		// The format delivery: its content events arrive as they come, so
		// a stream can be closed after the first one.
		s, err := c.Account("a").ChatStream(context.Background(), orderRequest(asFormat(plexon.JSONSchema("order_status", orderSchema))))
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	firstContent := func(s *plexon.ChatStream) {
		for s.Next() {
			if s.Event().Type == plexon.ChatContent {
				return
			}
		}
	}
	checked := func(t *testing.T, resp *plexon.ChatResponse, err error) {
		t.Helper()
		var se *plexon.SchemaError
		if !errors.As(err, &se) || err.Error() != wantErr {
			t.Fatalf("err = %v, want the mismatch\n%s", err, wantErr)
		}
		if se.Response != resp || resp.Response != `{"status":1}` {
			t.Errorf("response = %q", resp.Response)
		}
	}

	t.Run("closed mid-stream", func(t *testing.T) {
		s := open(t, fakeserver.Stream(streamedAnswer(text)...))
		firstContent(s)
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
		resp, err := s.Collect()
		if err != nil {
			t.Fatalf("err = %v, want none: the answer never finished", err)
		}
		if resp.Response != "```js" {
			t.Errorf("response = %q, want the text as it arrived", resp.Response)
		}
		if got := string(resp.Document()); got != "```js" {
			t.Errorf("document = %q", got)
		}
	})
	t.Run("read to the end, then closed", func(t *testing.T) {
		s := open(t, fakeserver.Stream(streamedAnswer(text)...))
		for s.Next() {
		}
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
		resp, err := s.Collect()
		checked(t, resp, err)
	})
	t.Run("a loop left early without Close", func(t *testing.T) {
		s := open(t, fakeserver.Stream(streamedAnswer(text)...))
		firstContent(s)
		resp, err := s.Collect()
		checked(t, resp, err)
	})
	t.Run("a whole body closed early", func(t *testing.T) {
		s := open(t, fakeserver.JSON(200, plainAnswer(text)))
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
		resp, err := s.Collect()
		checked(t, resp, err)
		wantServed(t, resp)
	})
}

// A stream call answered as one whole body is read once, like a stream: a
// second marker, or one inside a fence, stays in the document. As in
// TestChatReadsTheAnswerOnce the document misses its schema, so no mend is
// accepted: it leaves out eta_days on purpose, since a valid inner document
// is taken out by the edges mend and matches (see the two marker vectors in
// testdata/schemamend/edges.json).
func TestChatStreamWholeAnswerIsReadOnce(t *testing.T) {
	for name, tc := range map[string]struct{ text, response string }{
		"two markers": {
			"<final>true</final><final>false</final>{\"status\":\"s\"}",
			"<final>false</final>{\"status\":\"s\"}",
		},
		"a marker inside a fence": {
			"```json\n<final>true</final>{\"status\":\"s\"}\n```",
			"<final>true</final>{\"status\":\"s\"}",
		},
	} {
		t.Run(name, func(t *testing.T) {
			c, fs := newClient(t, companyKey)
			fs.On("POST /api/v1/chat", fakeserver.JSON(200, plainAnswer(tc.text)))
			s, err := c.Account("a").ChatStream(context.Background(), orderRequest(plexon.JSONSchema("order_status", orderSchema)))
			if err != nil {
				t.Fatal(err)
			}
			resp, err := s.Collect()
			var se *plexon.SchemaError
			if !errors.As(err, &se) || !reflect.DeepEqual(se.Problems, []plexon.SchemaProblem{{Message: "not a JSON document"}}) {
				t.Fatalf("err = %v, want not a JSON document", err)
			}
			if resp.Response != tc.response {
				t.Errorf("response = %q, want %q", resp.Response, tc.response)
			}
		})
	}
}

// nestedSchema is a chain of {"items": ...} whose outermost object is level
// 1 and whose innermost {} is level n.
func nestedSchema(n int) json.RawMessage {
	return json.RawMessage(strings.Repeat(`{"items":`, n-1) + `{}` + strings.Repeat(`}`, n-1))
}

// A schema nested 512 levels deep is checked; one level more is refused
// before sending, through a format and through CheckArguments alike.
func TestSchemaNestingLimit(t *testing.T) {
	c, fs := newClient(t, companyKey)
	fs.On("POST /api/v1/chat", fakeserver.JSON(200, plainAnswer(`[[]]`)))
	acct := c.Account("a")
	if _, err := acct.Chat(context.Background(), orderRequest(plexon.JSONSchema("deep", nestedSchema(512)))); err != nil {
		t.Fatalf("512 levels: %v", err)
	}
	const core = "schema is nested deeper than 512 levels"
	_, err := acct.Chat(context.Background(), orderRequest(plexon.JSONSchema("deep", nestedSchema(513))))
	if want := "plexon: invalid response format: " + core + "; set SkipCheck to send the schema as written"; err == nil || err.Error() != want {
		t.Errorf("513 levels through a format:\n got %v\nwant %s", err, want)
	}
	if !errors.Is(err, plexon.ErrUnsupportedSchema) || !errors.Is(err, plexon.ErrInvalidResponseFormat) {
		t.Errorf("%v: wrong sentinels", err)
	}
	if n := len(fs.Requests()); n != 1 {
		t.Errorf("%d requests, want 1", n)
	}
	err = callWith(`[]`).CheckArguments(plexon.Tool{Name: "deep", InputSchema: nestedSchema(513)})
	if want := `plexon: tool "deep": ` + core; err == nil || err.Error() != want {
		t.Errorf("513 levels through CheckArguments:\n got %v\nwant %s", err, want)
	}
	if !errors.Is(err, plexon.ErrUnsupportedSchema) || errors.Is(err, plexon.ErrInvalidResponseFormat) {
		t.Errorf("%v: wrong sentinels", err)
	}
	if err := callWith(`[]`).CheckArguments(plexon.Tool{Name: "deep", InputSchema: nestedSchema(512)}); err != nil {
		t.Errorf("512 levels through CheckArguments: %v", err)
	}
}

// A schema handed over as text and nested past Go's own encoder limit
// (10000) still answers the depth text, not "schema does not encode",
// through a format on both paths and through CheckArguments.
func TestSchemaNestingBeyondTheEncoder(t *testing.T) {
	const core = "schema is nested deeper than 512 levels"
	deep := nestedSchema(10001)
	c, fs := newClient(t, companyKey)
	_, err := c.Account("a").Chat(context.Background(), orderRequest(plexon.JSONSchema("deep", deep)))
	if want := "plexon: invalid response format: " + core + "; set SkipCheck to send the schema as written"; err == nil || err.Error() != want {
		t.Errorf("through a format:\n got %v\nwant %s", err, want)
	}
	if n := len(fs.Requests()); n != 0 {
		t.Errorf("%d requests, want 0", n)
	}
	resp := &plexon.ChatResponse{Response: `[]`}
	f := plexon.JSONSchema("deep", deep)
	if err := resp.CheckFormat(f); err == nil || err.Error() != "plexon: invalid response format: "+core+"; set SkipCheck to send the schema as written" {
		t.Errorf("CheckFormat: %v", err)
	}
	f.SkipCheck = true
	if err := resp.CheckFormat(f); err == nil || err.Error() != "plexon: the schema cannot be checked: "+core || errors.Is(err, plexon.ErrInvalidResponseFormat) {
		t.Errorf("CheckFormat with SkipCheck: %v", err)
	}
	err = callWith(`[]`).CheckArguments(plexon.Tool{Name: "deep", InputSchema: deep})
	if want := `plexon: tool "deep": ` + core; err == nil || err.Error() != want {
		t.Errorf("CheckArguments:\n got %v\nwant %s", err, want)
	}
}

// checkFormatVector is one entry of testdata/schematexts/checkformat.json.
type checkFormatVector struct {
	Name      string          `json:"name"`
	Schema    json.RawMessage `json:"schema"`
	SkipCheck bool            `json:"skip_check"`
	Message   string          `json:"message"`
}

// CheckFormat on a schema the check cannot read: without SkipCheck the text
// tells the caller to set it; with SkipCheck already set it does not, and
// the format is not called invalid.
func TestCheckFormatRefusalTexts(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("testdata", "schematexts", "checkformat.json"))
	if err != nil {
		t.Fatal(err)
	}
	var vs []checkFormatVector
	if err := json.Unmarshal(b, &vs); err != nil || len(vs) == 0 {
		t.Fatalf("checkformat.json: %d vectors (%v)", len(vs), err)
	}
	resp := &plexon.ChatResponse{Response: `{"status":"x","eta_days":1}`}
	for _, v := range vs {
		t.Run(v.Name, func(t *testing.T) {
			f := plexon.JSONSchema("answer", v.Schema)
			f.SkipCheck = v.SkipCheck
			// Twice, and once more after the other path ran on the same
			// format: no text of one path may be handed to the other.
			for range 2 {
				wantCheckFormatText(t, resp.CheckFormat(f), v)
			}
			f.SkipCheck = !v.SkipCheck
			_ = resp.CheckFormat(f)
			f.SkipCheck = v.SkipCheck
			wantCheckFormatText(t, resp.CheckFormat(f), v)
		})
	}
}

func wantCheckFormatText(t *testing.T, err error, v checkFormatVector) {
	t.Helper()
	if err == nil || err.Error() != v.Message {
		t.Errorf("err\n got %v\nwant %s", err, v.Message)
	}
	if !errors.Is(err, plexon.ErrUnsupportedSchema) {
		t.Errorf("%v is not ErrUnsupportedSchema", err)
	}
	if errors.Is(err, plexon.ErrInvalidResponseFormat) == v.SkipCheck {
		t.Errorf("errors.Is(%v, ErrInvalidResponseFormat) = %v with SkipCheck %v", err, v.SkipCheck, v.SkipCheck)
	}
	if errors.Is(err, plexon.ErrSchemaMismatch) {
		t.Errorf("%v is a mismatch", err)
	}
}

func TestChatReportsAtMostTenProblems(t *testing.T) {
	props, required := map[string]any{}, []string{}
	for i := range 12 {
		name := fmt.Sprintf("f%02d", i)
		props[name] = map[string]any{"type": "integer"}
		required = append(required, name)
	}
	f := plexon.JSONSchema("many", map[string]any{"type": "object", "properties": props, "required": required})
	chatBoth(t, orderRequest(f), `{}`, func(t *testing.T, resp *plexon.ChatResponse, err error) {
		var se *plexon.SchemaError
		if !errors.As(err, &se) || len(se.Problems) != 10 {
			t.Fatalf("err = %v", err)
		}
		if se.Problems[9].Message != `missing required property "f09"` {
			t.Errorf("tenth problem = %+v", se.Problems[9])
		}
	})
}

func TestCheckFormat(t *testing.T) {
	resp := &plexon.ChatResponse{Response: "```json\n{\"status\":1}\n```"}
	if err := resp.CheckFormat(nil); err != nil {
		t.Errorf("a nil format: %v", err)
	}
	f := plexon.JSONSchema("order_status", orderSchema)
	f.SkipCheck = true
	err := resp.CheckFormat(f)
	var se *plexon.SchemaError
	if !errors.As(err, &se) || se.Response != resp {
		t.Fatalf("CheckFormat ignored no SkipCheck: err = %v", err)
	}
	want := `plexon: the JSON document does not match its schema: (root): missing required property "eta_days"; /status: expected string, got integer`
	if err.Error() != want {
		t.Errorf("text\n got %s\nwant %s", err, want)
	}
	if resp.Response != "```json\n{\"status\":1}\n```" {
		t.Errorf("CheckFormat changed the response: %q", resp.Response)
	}
	if got := string(resp.Document()); got != `{"status":1}` {
		t.Errorf("document = %s", got)
	}
	if err := resp.CheckFormat(plexon.JSONSchema("p", patternSchema)); !errors.Is(err, plexon.ErrUnsupportedSchema) || !errors.Is(err, plexon.ErrInvalidResponseFormat) {
		t.Errorf("a refused schema: %v", err)
	}
	ok := &plexon.ChatResponse{Response: `{"status":"x","eta_days":0}`}
	if err := ok.CheckFormat(plexon.JSONSchema("order_status", orderSchema)); err != nil {
		t.Errorf("a match: %v", err)
	}
}

// repairVector is one entry of testdata/schematexts/repair.json.
type repairVector struct {
	Name     string                 `json:"name"`
	Answer   string                 `json:"answer"`
	Problems []plexon.SchemaProblem `json:"problems"`
	Message  string                 `json:"message"`
}

// The repair request is the old conversation, the bad answer when there was
// one, and the pinned repair text; it is sent as built, byte for byte.
func TestRepairRequest(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("testdata", "schematexts", "repair.json"))
	if err != nil {
		t.Fatal(err)
	}
	var vs []repairVector
	if err := json.Unmarshal(b, &vs); err != nil || len(vs) == 0 {
		t.Fatalf("repair.json: %d vectors (%v)", len(vs), err)
	}
	str := func(s string) string { b, _ := json.Marshal(s); return string(b) }
	for _, v := range vs {
		var responses map[string]*plexon.ChatResponse
		if v.Answer != "" {
			responses = map[string]*plexon.ChatResponse{"an answer": {Response: v.Answer}}
		} else {
			responses = map[string]*plexon.ChatResponse{"a nil response": nil, "an empty response": {Response: ""}}
		}
		for kind, resp := range responses {
			t.Run(v.Name+"/"+kind, func(t *testing.T) {
				// The text form over the format delivery, the body of
				// Plan 76's vectors.
				f := asFormat(plexon.JSONSchema("answer", answerSchema))
				// Room to spare, so an append in place would land in the
				// caller's backing array.
				msgs := make([]plexon.Message, 1, 8)
				msgs[0] = plexon.UserText("x")
				req := plexon.ChatRequest{Messages: msgs, ResponseFormat: f, SessionID: "s1"}
				se := &plexon.SchemaError{Response: resp, Problems: v.Problems}
				repair := se.RepairRequest(req)

				if repair.ResponseFormat != f || repair.SessionID != "s1" {
					t.Errorf("the other fields changed: %+v", repair)
				}
				if len(req.Messages) != 1 || req.Messages[0].Content.Text != "x" {
					t.Errorf("the caller's messages changed: %+v", req.Messages)
				}
				if spare := msgs[:2]; spare[1].Role != "" {
					t.Errorf("the repair was written into the caller's backing array: %+v", spare[1])
				}
				if &repair.Messages[0] == &req.Messages[0] {
					t.Error("the repair shares the caller's backing array")
				}

				c, fs := newClient(t, companyKey)
				fs.On("POST /api/v1/chat", fakeserver.JSON(200, plainAnswer(`{"ok":true}`)))
				if _, err := c.Account("a").Chat(context.Background(), repair); err != nil {
					t.Fatal(err)
				}
				msgsWire := `{"role":"user","content":"x"},`
				if v.Answer != "" {
					msgsWire += `{"role":"assistant","content":` + str(v.Answer) + `},`
				}
				msgsWire += `{"role":"user","content":` + str(v.Message) + `}`
				want := `{"flags":{"mode":"ask"},"messages":[` + msgsWire + `],"provider":{"name":"plexon","model":"plexon-1.0"},"session_id":"s1","response_format":{"type":"json_schema","json_schema":{"name":"answer","schema":` + string(answerSchema) + `,"strict":true}}}`
				if got := string(fs.Last().Body); got != want {
					t.Errorf("body:\n got %s\nwant %s", got, want)
				}
			})
		}
	}
}

// A repair built from a real mismatch carries the mended answer, not the
// fenced text the model wrote.
func TestRepairRequestAfterAChat(t *testing.T) {
	c, fs := newClient(t, companyKey)
	fs.On("POST /api/v1/chat", fakeserver.JSON(200, plainAnswer("```json\n{\"ok\":\"yes\"}\n```")))
	req := plexon.ChatRequest{Messages: []plexon.Message{plexon.UserText("x")}, ResponseFormat: plexon.JSONSchema("answer", answerSchema)}
	_, err := c.Account("a").Chat(context.Background(), req)
	var se *plexon.SchemaError
	if !errors.As(err, &se) {
		t.Fatalf("err = %v", err)
	}
	repair := se.RepairRequest(req)
	want := []plexon.Message{plexon.UserText("x"), plexon.AssistantText(`{"ok":"yes"}`), plexon.UserText("Your previous answer did not match the required JSON schema. Problems: /ok: expected boolean, got string. Answer again with the JSON document only: no Markdown code fence and no other text.")}
	if !reflect.DeepEqual(repair.Messages, want) {
		t.Errorf("messages\n got %+v\nwant %+v", repair.Messages, want)
	}
	if n := len(fs.Requests()); n != 1 {
		t.Errorf("%d requests, want 1: the library sends nothing on its own", n)
	}
}

// A repair request carries no Knowledge: its last message is the repair
// instruction, so the server would search for those words and charge the
// question's fee again. The caller's request keeps its own.
func TestRepairRequestCarriesNoKnowledge(t *testing.T) {
	ask := &plexon.KnowledgeAsk{Stores: []string{"menu"}}
	req := plexon.ChatRequest{
		Messages:       []plexon.Message{plexon.UserText("x")},
		ResponseFormat: plexon.JSONSchema("answer", answerSchema),
		Knowledge:      ask,
	}
	se := &plexon.SchemaError{Response: &plexon.ChatResponse{Response: "{}"}, Problems: []plexon.SchemaProblem{{Path: "/ok", Message: "missing"}}}
	repair := se.RepairRequest(req)
	if repair.Knowledge != nil {
		t.Errorf("repair.Knowledge = %+v, want nil", repair.Knowledge)
	}
	if req.Knowledge != ask {
		t.Error("the caller's request lost its Knowledge")
	}

	c, fs := newClient(t, companyKey)
	fs.On("POST /api/v1/chat", fakeserver.JSON(200, plainAnswer(`{"ok":true}`)))
	if _, err := c.Account("a").Chat(context.Background(), repair); err != nil {
		t.Fatal(err)
	}
	if body := string(fs.Last().Body); strings.Contains(body, `"knowledge"`) {
		t.Errorf("the repair request sent knowledge: %s", body)
	}
}

var cityTool = plexon.Tool{Name: "get_weather", Description: "The weather in a city.", InputSchema: map[string]any{
	"type":                 "object",
	"properties":           map[string]any{"city": map[string]any{"type": "string"}, "days": map[string]any{"type": "integer", "minimum": 1}},
	"required":             []string{"city"},
	"additionalProperties": false,
}}

func callWith(args string) plexon.ToolCall {
	return plexon.ToolCall{ID: "call_1", Type: "function", Function: plexon.FunctionCall{Name: "get_weather", Arguments: args}}
}

func TestCheckArguments(t *testing.T) {
	if err := callWith(`{"city":"Athens","days":2}`).CheckArguments(cityTool); err != nil {
		t.Errorf("matching arguments: %v", err)
	}

	err := callWith(` {"days":0,"wind":true} `).CheckArguments(cityTool)
	var se *plexon.SchemaError
	if !errors.As(err, &se) || !errors.Is(err, plexon.ErrSchemaMismatch) || se.Response != nil {
		t.Fatalf("a mismatch: err = %#v", err)
	}
	want := `plexon: the JSON document does not match its schema: (root): missing required property "city"; /days: must be at least 1; /wind: property is not allowed`
	if err.Error() != want {
		t.Errorf("text\n got %s\nwant %s", err, want)
	}

	for _, args := range []string{"", " \n "} {
		err := callWith(args).CheckArguments(cityTool)
		if !errors.As(err, &se) || len(se.Problems) != 1 || se.Problems[0].String() != `(root): missing required property "city"` {
			t.Errorf("arguments %q are not read as {}: %v", args, err)
		}
	}
	open := plexon.Tool{Name: "t", InputSchema: json.RawMessage(`{"type":"object"}`)}
	if err := callWith("").CheckArguments(open); err != nil {
		t.Errorf("empty arguments against an open object: %v", err)
	}

	err = callWith(`city=Athens`).CheckArguments(cityTool)
	if !errors.As(err, &se) || len(se.Problems) != 1 || se.Problems[0].Message != "not a JSON document" {
		t.Errorf("arguments that are not JSON: %v", err)
	}
	if err := callWith("```json\n{\"city\":\"Athens\"}\n```").CheckArguments(cityTool); !errors.Is(err, plexon.ErrSchemaMismatch) {
		t.Errorf("a fence was taken off the arguments: %v", err)
	}
}

func TestCheckArgumentsRefusesASchemaItCannotRead(t *testing.T) {
	for name, tc := range map[string]struct {
		schema any
		want   string
	}{
		"a refused keyword": {patternSchema, `plexon: tool "get_weather": schema keyword "pattern" at /properties/code/pattern is not supported by the check`},
		"a boolean":         {json.RawMessage(`true`), `plexon: tool "get_weather": schema at (root) is not an object or a boolean`},
		"a list":            {[]string{"type"}, `plexon: tool "get_weather": schema at (root) is not an object or a boolean`},
		"nil":               {nil, `plexon: tool "get_weather": schema at (root) is not an object or a boolean`},
	} {
		t.Run(name, func(t *testing.T) {
			tool := plexon.Tool{Name: "get_weather", InputSchema: tc.schema}
			err := callWith(`{}`).CheckArguments(tool)
			if err == nil || err.Error() != tc.want {
				t.Errorf("err\n got %v\nwant %s", err, tc.want)
			}
			if !errors.Is(err, plexon.ErrUnsupportedSchema) || errors.Is(err, plexon.ErrInvalidResponseFormat) || errors.Is(err, plexon.ErrSchemaMismatch) {
				t.Errorf("%v: wrong sentinels", err)
			}
		})
	}
}

// A tool whose schema the check cannot read is still sent: CheckArguments
// runs only when the caller calls it.
func TestChatSendsAToolTheCheckCannotRead(t *testing.T) {
	c, fs := newClient(t, companyKey)
	fs.On("POST /api/v1/chat", fakeserver.JSON(200, toolCallAnswer("")))
	tool := plexon.Tool{Name: "get_weather", Description: "d", InputSchema: patternSchema}
	resp, err := c.Account("a").Chat(context.Background(), plexon.ChatRequest{Messages: []plexon.Message{plexon.UserText("x")}, Tools: []plexon.Tool{tool}})
	if err != nil {
		t.Fatal(err)
	}
	if n := len(fs.Requests()); n != 1 {
		t.Fatalf("%d requests, want 1", n)
	}
	if err := resp.ToolCalls[0].CheckArguments(tool); !errors.Is(err, plexon.ErrUnsupportedSchema) {
		t.Errorf("err = %v", err)
	}
}
