package plexon_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/hellenic-development/plexon-go"
	"github.com/hellenic-development/plexon-go/internal/fakeserver"
)

// chatKnowledgeFile reads a file of testdata/ as it is.
func chatKnowledgeFile(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// knowledgeStreamLines answers the SSE transcript of a golden as the lines a
// fake stream writes: every line that is not blank, in order.
func knowledgeStreamLines(t *testing.T, name string) []string {
	t.Helper()
	var lines []string
	for l := range strings.SplitSeq(string(chatKnowledgeFile(t, name)), "\n") {
		if l = strings.TrimRight(l, "\r"); l != "" {
			lines = append(lines, l)
		}
	}
	return lines
}

// wantKnowledge is what the response and stream goldens carry.
var wantKnowledge = &plexon.KnowledgeUsage{
	Served: true,
	Passages: []plexon.KnowledgeUsagePassage{
		{Ref: "kp_3q8XvT2mLr9a", Store: "harbour-kayaks", Document: "rentals/opening-hours.md", Path: []string{"Opening hours", "Saturday"}, Chars: 412},
		{Ref: "kp_7HnB0cWd4pYe", Store: "kayak-club-handbook", Document: "handbook/holidays.md", Path: []string{"Public holidays"}, Chars: 268},
	},
	Chars: 680,
}

const knowledgeAnswer = "Yes. On Saturday the club opens at 9:00 and closes at 14:00 (opening-hours.md)."

// The request golden is the body the library sends for an ask beside tools
// and a response format with the format delivery: knowledge after mcp_tools,
// response_format last.
func TestChatKnowledgeRequestMatchesTheGolden(t *testing.T) {
	c, fs := newClient(t, companyKey)
	fs.On("POST /api/v1/chat", fakeserver.JSON(200, `{"success":true,"response":"{\"open\":true}"}`))
	_, err := c.Account("a").Chat(context.Background(), plexon.ChatRequest{
		Messages:  []plexon.Message{plexon.UserText("Is the club open on Saturday morning?")},
		SessionID: "visitor-7f3a",
		Tools: []plexon.Tool{{
			Name:        "book_kayak",
			Description: "Books a kayak at the club for one day.",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"day":{"type":"string"}},"required":["day"]}`),
		}},
		Knowledge: &plexon.KnowledgeAsk{
			Stores:     []string{"harbour-kayaks", "kayak-club-handbook"},
			Query:      "Saturday opening hours",
			MaxResults: 6,
			MaxChars:   6000,
		},
		ResponseFormat: asFormat(plexon.JSONSchema("answer", json.RawMessage(`{"type":"object","properties":{"open":{"type":"boolean"},"hours":{"type":"string"}},"required":["open"]}`))),
	})
	if err != nil {
		t.Fatal(err)
	}
	var want bytes.Buffer
	if err := json.Compact(&want, chatKnowledgeFile(t, "chat_knowledge_request.json")); err != nil {
		t.Fatal(err)
	}
	if got := string(fs.Last().Body); got != want.String() {
		t.Errorf("body:\n got %s\nwant %s", got, want.String())
	}
}

func TestChatSendsKnowledgeOnlyWhenAsked(t *testing.T) {
	c, fs := newClient(t, companyKey)
	fs.On("POST /api/v1/chat", fakeserver.JSON(200, `{"success":true,"response":"Hi"}`))
	acct := c.Account("a")
	for _, tc := range []struct {
		name string
		ask  *plexon.KnowledgeAsk
		want string // the knowledge value, "" for no key
	}{
		{"nil asks for nothing", nil, ""},
		{"empty asks for every store", &plexon.KnowledgeAsk{}, `{}`},
		{"stores only", &plexon.KnowledgeAsk{Stores: []string{"harbour-kayaks"}}, `{"stores":["harbour-kayaks"]}`},
		// Blank names go out as given: the server refuses them, rather than
		// the library turning "this store" into "every store".
		{"an empty name sent as given", &plexon.KnowledgeAsk{Stores: []string{""}}, `{"stores":[""]}`},
		{"a blank name sent as given", &plexon.KnowledgeAsk{Stores: []string{" ", "a"}}, `{"stores":[" ","a"]}`},
		{"an empty list", &plexon.KnowledgeAsk{Stores: []string{}}, `{}`},
		{"query only", &plexon.KnowledgeAsk{Query: "Saturday hours"}, `{"query":"Saturday hours"}`},
		{"all four", &plexon.KnowledgeAsk{Stores: []string{"s"}, Query: "q", MaxResults: 3, MaxChars: 900}, `{"stores":["s"],"query":"q","max_results":3,"max_chars":900}`},
		// The server's refusal is the contract, not the client's.
		{"out of range sent as given", &plexon.KnowledgeAsk{MaxResults: 99, MaxChars: 10}, `{"max_results":99,"max_chars":10}`},
		{"negatives sent as given", &plexon.KnowledgeAsk{MaxResults: -1, MaxChars: -5}, `{"max_results":-1,"max_chars":-5}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var before []string
			if tc.ask != nil {
				before = slices.Clone(tc.ask.Stores)
			}
			if _, err := acct.Chat(context.Background(), plexon.ChatRequest{Messages: []plexon.Message{plexon.UserText("x")}, Knowledge: tc.ask}); err != nil {
				t.Fatal(err)
			}
			var body map[string]json.RawMessage
			if err := json.Unmarshal(fs.Last().Body, &body); err != nil {
				t.Fatal(err)
			}
			got, has := body["knowledge"]
			if tc.want == "" && has {
				t.Errorf("sent knowledge %s, want no key", got)
			}
			if tc.want != "" && string(got) != tc.want {
				t.Errorf("sent knowledge %q, want %q", got, tc.want)
			}
			if tc.ask != nil && !slices.Equal(tc.ask.Stores, before) {
				t.Errorf("the caller's stores were changed to %q", tc.ask.Stores)
			}
		})
	}
}

// knowledge rides right after web_tools and before response_format, which
// stays the last key. The server refuses the two together; the library sends
// what it is given.
func TestChatKnowledgeKeyOrder(t *testing.T) {
	c, fs := newClient(t, companyKey)
	fs.On("POST /api/v1/chat", fakeserver.JSON(200, `{"success":true,"response":"{\"ok\":true}"}`))
	for _, stream := range []bool{false, true} {
		req := plexon.ChatRequest{
			Messages:       []plexon.Message{plexon.UserText("x")},
			Examples:       []plexon.Example{{Input: "i", Output: "o"}},
			WebTools:       &plexon.WebTools{Search: true},
			Knowledge:      &plexon.KnowledgeAsk{Stores: []string{"harbour-kayaks"}},
			ResponseFormat: plexon.JSONSchema("answer", answerSchema),
		}
		streamKey := ""
		if stream {
			streamKey = `"stream":true,`
			s, err := c.Account("a").ChatStream(context.Background(), req)
			if err != nil {
				t.Fatal(err)
			}
			s.Close()
		} else if _, err := c.Account("a").Chat(context.Background(), req); err != nil {
			t.Fatal(err)
		}
		want := `{"flags":{"mode":"ask"},"messages":[{"role":"user","content":"x"}],"provider":{"name":"plexon","model":"plexon-1.0"},` + streamKey +
			`"examples":[{"input":"i","output":"o"}],"web_tools":{"search":true},"knowledge":{"stores":["harbour-kayaks"]},"response_format":{"type":"json_schema","json_schema":{"name":"answer","schema":` + string(answerSchema) + `,"strict":true}}}`
		if got := string(fs.Last().Body); got != want {
			t.Errorf("stream %v body:\n got %s\nwant %s", stream, got, want)
		}
	}
}

func TestChatDecodesKnowledge(t *testing.T) {
	c, fs := newClient(t, companyKey)
	fs.On("POST /api/v1/chat", fakeserver.JSON(200, string(chatKnowledgeFile(t, "chat_knowledge_response.json"))))
	resp, err := c.Account("a").Chat(context.Background(), plexon.ChatRequest{Messages: []plexon.Message{plexon.UserText("x")}, Knowledge: &plexon.KnowledgeAsk{}})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(resp.Knowledge, wantKnowledge) {
		t.Errorf("knowledge = %+v, want %+v", resp.Knowledge, wantKnowledge)
	}
	if resp.Response != knowledgeAnswer || resp.Metered == nil || resp.Metered.CostMicrocredits != 531280 {
		t.Errorf("response = %q, metered = %+v", resp.Response, resp.Metered)
	}
}

// A stream asked for and answered as one body still delivers the knowledge
// event first.
func TestChatStreamWholeBodyDeliversKnowledge(t *testing.T) {
	c, fs := newClient(t, companyKey)
	fs.On("POST /api/v1/chat", fakeserver.JSON(200, string(chatKnowledgeFile(t, "chat_knowledge_response.json"))))
	s, err := c.Account("a").ChatStream(context.Background(), plexon.ChatRequest{Messages: []plexon.Message{plexon.UserText("x")}, Knowledge: &plexon.KnowledgeAsk{}})
	if err != nil {
		t.Fatal(err)
	}
	var types []plexon.ChatEventType
	for ev, err := range s.All() {
		if err != nil {
			t.Fatal(err)
		}
		types = append(types, ev.Type)
		if ev.Type == plexon.ChatKnowledge {
			if !reflect.DeepEqual(ev.Knowledge, wantKnowledge) {
				t.Errorf("event knowledge = %+v", ev.Knowledge)
			}
			ev.Knowledge.Passages[0].Ref = "edited"
		}
	}
	if len(types) == 0 || types[0] != plexon.ChatKnowledge {
		t.Errorf("event types = %v, want knowledge first", types)
	}
	if resp := s.Response(); !reflect.DeepEqual(resp.Knowledge, wantKnowledge) {
		t.Errorf("gathered knowledge = %+v", resp.Knowledge)
	}
}

func TestChatWithoutKnowledgeHasNone(t *testing.T) {
	c, fs := newClient(t, companyKey)
	fs.On("POST /api/v1/chat", fakeserver.JSON(200, `{"success":true,"response":"Hi"}`))
	resp, err := c.Account("a").Chat(context.Background(), plexon.ChatRequest{Messages: []plexon.Message{plexon.UserText("x")}})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Knowledge != nil {
		t.Errorf("knowledge = %+v on a call that did not ask", resp.Knowledge)
	}
}

func TestChatStreamDeliversKnowledgeFirst(t *testing.T) {
	c, fs := newClient(t, companyKey)
	fs.On("POST /api/v1/chat", fakeserver.Stream(knowledgeStreamLines(t, "chat_knowledge_stream.txt")...))
	s, err := c.Account("a").ChatStream(context.Background(), plexon.ChatRequest{Messages: []plexon.Message{plexon.UserText("x")}, Knowledge: &plexon.KnowledgeAsk{}})
	if err != nil {
		t.Fatal(err)
	}
	var types []plexon.ChatEventType
	var first *plexon.KnowledgeUsage
	for ev, err := range s.All() {
		if err != nil {
			t.Fatal(err)
		}
		types = append(types, ev.Type)
		if ev.Type == plexon.ChatKnowledge {
			first = ev.Knowledge
		}
	}
	want := []plexon.ChatEventType{plexon.ChatKnowledge, plexon.ChatContent, plexon.ChatContent, plexon.ChatUsage, plexon.ChatMetered}
	if !slices.Equal(types, want) {
		t.Errorf("event types = %v, want %v", types, want)
	}
	if !reflect.DeepEqual(first, wantKnowledge) {
		t.Errorf("event knowledge = %+v", first)
	}
	// The event's usage is its own copy: editing it leaves the gathered one.
	first.Passages[0].Document = "edited"
	first.Passages[0].Path[0] = "edited"
	resp, err := s.Collect()
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(resp.Knowledge, wantKnowledge) {
		t.Errorf("collected knowledge = %+v", resp.Knowledge)
	}
	if resp.Response != knowledgeAnswer {
		t.Errorf("response = %q", resp.Response)
	}
	// Response answers a copy too.
	resp.Knowledge.Passages[1].Path[0] = "edited"
	if again := s.Response(); !reflect.DeepEqual(again.Knowledge, wantKnowledge) {
		t.Errorf("editing a Response changed the stream's: %+v", again.Knowledge)
	}
}

// The server sends the usage once per call. A second frame, should one ever
// come, is not delivered and does not replace the first.
func TestChatStreamKnowledgeOnce(t *testing.T) {
	c, fs := newClient(t, companyKey)
	fs.On("POST /api/v1/chat", fakeserver.Stream(
		`data:{"type":"knowledge","knowledge":{"served":true,"passages":[],"chars":0}}`,
		`data:{"type":"content","content":"Hi"}`,
		`data:{"type":"knowledge","knowledge":{"served":false,"passages":[],"chars":0,"reason":"busy"}}`,
		`data:[DONE]`))
	s, err := c.Account("a").ChatStream(context.Background(), plexon.ChatRequest{Messages: []plexon.Message{plexon.UserText("x")}, Knowledge: &plexon.KnowledgeAsk{}})
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for ev, err := range s.All() {
		if err != nil {
			t.Fatal(err)
		}
		if ev.Type == plexon.ChatKnowledge {
			n++
		}
	}
	if n != 1 {
		t.Errorf("%d knowledge events, want 1", n)
	}
	if k := s.Response().Knowledge; k == nil || !k.Served || k.Reason != "" {
		t.Errorf("knowledge = %+v, want the first frame's", k)
	}
}

func TestChatStreamCutKeepsKnowledge(t *testing.T) {
	c, fs := newClient(t, companyKey)
	lines := knowledgeStreamLines(t, "chat_knowledge_stream.txt")
	fs.On("POST /api/v1/chat", fakeserver.Stream(lines[:3]...)) // keep-alive, knowledge, first content: no [DONE]
	s, err := c.Account("a").ChatStream(context.Background(), plexon.ChatRequest{Messages: []plexon.Message{plexon.UserText("x")}, Knowledge: &plexon.KnowledgeAsk{}})
	if err != nil {
		t.Fatal(err)
	}
	resp, err := s.Collect()
	if !errors.Is(err, plexon.ErrStreamCut) {
		t.Fatalf("err = %v, want ErrStreamCut", err)
	}
	if !reflect.DeepEqual(resp.Knowledge, wantKnowledge) {
		t.Errorf("the knowledge that arrived was lost: %+v", resp.Knowledge)
	}
}

func TestChatKnowledgeNotServed(t *testing.T) {
	for _, tc := range []struct {
		reason plexon.KnowledgeReason
		wire   string
	}{
		{plexon.KnowledgeUnavailable, "unavailable"},
		{plexon.KnowledgeBusy, "busy"},
		{plexon.KnowledgeReasonNoQuery, "no_query"},
		{"overloaded", "overloaded"}, // an unknown reason is still delivered
	} {
		t.Run(tc.wire, func(t *testing.T) {
			if string(tc.reason) != tc.wire {
				t.Fatalf("reason %q, want %q", tc.reason, tc.wire)
			}
			usage := `{"served":false,"passages":[],"chars":0,"reason":"` + tc.wire + `"}`
			want := &plexon.KnowledgeUsage{Served: false, Passages: []plexon.KnowledgeUsagePassage{}, Reason: tc.reason}

			c, fs := newClient(t, companyKey)
			fs.On("POST /api/v1/chat", fakeserver.JSON(200, `{"success":true,"response":"Hi","knowledge":`+usage+`}`))
			resp, err := c.Account("a").Chat(context.Background(), plexon.ChatRequest{Messages: []plexon.Message{plexon.UserText("x")}, Knowledge: &plexon.KnowledgeAsk{}})
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(resp.Knowledge, want) {
				t.Errorf("plain: knowledge = %+v", resp.Knowledge)
			}

			c, fs = newClient(t, companyKey)
			fs.On("POST /api/v1/chat", fakeserver.Stream(`data:{"type":"knowledge","knowledge":`+usage+`}`, `data:{"type":"content","content":"Hi"}`, `data:[DONE]`))
			s, err := c.Account("a").ChatStream(context.Background(), plexon.ChatRequest{Messages: []plexon.Message{plexon.UserText("x")}, Knowledge: &plexon.KnowledgeAsk{}})
			if err != nil {
				t.Fatal(err)
			}
			got, err := s.Collect()
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got.Knowledge, want) {
				t.Errorf("stream: knowledge = %+v", got.Knowledge)
			}
		})
	}
}

// A search that ran and found nothing is served, with an empty list.
func TestChatKnowledgeServedEmpty(t *testing.T) {
	c, fs := newClient(t, companyKey)
	fs.On("POST /api/v1/chat", fakeserver.JSON(200, `{"success":true,"response":"Hi","knowledge":{"served":true,"passages":[],"chars":0}}`))
	resp, err := c.Account("a").Chat(context.Background(), plexon.ChatRequest{Messages: []plexon.Message{plexon.UserText("x")}, Knowledge: &plexon.KnowledgeAsk{}})
	if err != nil {
		t.Fatal(err)
	}
	k := resp.Knowledge
	if k == nil || !k.Served || k.Passages == nil || len(k.Passages) != 0 || k.Chars != 0 || k.Reason != "" {
		t.Errorf("knowledge = %#v", k)
	}
}

// The server's refusals arrive as the errors a caller already handles.
func TestChatKnowledgeRefusalsCarryTheirKeys(t *testing.T) {
	type refusal struct {
		status  int
		key     plexon.ErrorKey
		message string
		is      error
	}
	cases := map[string]refusal{
		"store not found": {404, plexon.KeyKnowledgeStoreNotFound, "That knowledge store does not exist.", plexon.ErrKnowledgeStoreNotFound},
	}
	for name, msg := range map[string]string{
		"summarizer":  "knowledge cannot be used in summarizer mode. Leave knowledge out of a summary call.",
		"web tools":   "knowledge cannot be used together with web_tools. Send one or the other.",
		"no user":     "knowledge needs a user message to search for. Send the question as a user message.",
		"user key":    "knowledge reads a company's stores, so it needs a company key. Leave knowledge out of a call made with a user key.",
		"stores":      "knowledge.stores takes at most 16 stores.",
		"blank store": "knowledge.stores holds an empty name. Name each store by its id, slug or alias, or leave stores out to search every store of the company.",
		"max results": "knowledge.max_results must be 1 to 20.",
		"max chars":   "knowledge.max_chars must be 500 to 20000.",
		"picture":     "knowledge cannot be used on a call that makes a picture. Leave knowledge out.",
		"too many":    "That is too many stores for one search. One search takes at most 16 stores, and fewer when they are large. Name fewer in knowledge.stores; leaving stores out searches every store of the company.",
	} {
		cases[name] = refusal{400, plexon.KeyValidationError, msg, plexon.ErrValidation}
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			c, fs := newClient(t, companyKey)
			fs.On("POST /api/v1/chat", fakeserver.Error(tc.status, string(tc.key), tc.message))
			req := plexon.ChatRequest{Messages: []plexon.Message{plexon.UserText("x")}, Knowledge: &plexon.KnowledgeAsk{Stores: []string{"billing"}}}
			for _, call := range []func() error{
				func() error { _, err := c.Account("a").Chat(context.Background(), req); return err },
				func() error { _, err := c.Account("a").ChatStream(context.Background(), req); return err },
			} {
				err := call()
				var pe *plexon.Error
				if !errors.As(err, &pe) || pe.Key != tc.key || pe.Status != tc.status || pe.Message != tc.message || pe.InStream || pe.Retryable() {
					t.Errorf("err = %#v", err)
				}
				if !errors.Is(err, tc.is) {
					t.Errorf("errors.Is(%v, %v) is false", err, tc.is)
				}
			}
		})
	}
}
