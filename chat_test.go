package plexon_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/hellenic-development/plexon-go"
	"github.com/hellenic-development/plexon-go/internal/fakeserver"
	"github.com/kataras/httpclient"
)

const companyKey = "plx_c_0123456789012345678901234567890123456789abc"
const userKey = "plx_u_0123456789012345678901234567890123456789abc"

func newClient(t *testing.T, key string, opts ...plexon.Option) (*plexon.Client, *fakeserver.Server) {
	t.Helper()
	fs := fakeserver.New(t)
	return plexon.New(key, append([]plexon.Option{plexon.WithBaseURL(fs.URL)}, opts...)...), fs
}

// The events of the API page's "A streamed turn", with a keep-alive and a
// reasoning event added.
var bakeryStream = []string{
	`: plexon-keepalive`,
	`data:{"type":"reasoning","content":"","reasoning":"A short name.","tool_id":"","name":"","args":"","error":"","is_done":false}`,
	`data:{"type":"content","content":"\"Crumb & K","tool_id":"","name":"","args":"","error":"","is_done":false}`,
	`data: {"type":"content","content":"ettle\"","tool_id":"","name":"","args":"","error":"","is_done":false}`,
	`data:{"type":"usage","content":"","tool_id":"","name":"","args":"","error":"","is_done":false,"usage":{"prompt_tokens":8796,"completion_tokens":23,"total_tokens":8819}}`,
	`data:{"type":"service_tier","content":"","tool_id":"","name":"","args":"","error":"","is_done":false,"service_tier":"premium"}`,
	`data:{"type":"metered","content":"","tool_id":"","name":"","args":"","error":"","is_done":false,"metered":{"cost":0,"cost_microcredits":161760,"rate_card":"peak","included_used":0,"included_limit":0,"purchased":0,"pool":19732}}`,
	`data:[DONE]`,
}

func TestChatSendsThePageShape(t *testing.T) {
	c, fs := newClient(t, companyKey)
	fs.On("POST /api/v1/chat", fakeserver.JSON(200, `{"success": true, "response": "<final>true</final>\nHi. What are you working on?",
		"usage": {"prompt_tokens": 8824, "completion_tokens": 9, "total_tokens": 8833, "prompt_tokens_details": {"cached_tokens": 8704}},
		"metered": {"cost": 0, "cost_microcredits": 425280, "rate_card": "peak", "included_used": 0, "included_limit": 0, "purchased": 0, "pool": 19999}}`,
		"X-Plexon-Marketplaces: clinic"))

	acct := c.Account("cust-4821", plexon.WithGroup("staff"), plexon.WithCustomer("order+77"))
	resp, err := acct.Chat(context.Background(), plexon.ChatRequest{
		Messages:     []plexon.Message{plexon.UserText("Hi")},
		Persona:      "You are the help desk of Acme Bakery.",
		Instructions: "Acme Bakery opens at 7:00.",
		SmallPrompt:  true,
		SystemInfo:   &plexon.SystemInfo{DateTime: "2026-11-27"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Response != "Hi. What are you working on?" {
		t.Errorf("the marker was not stripped: %q", resp.Response)
	}
	if resp.Metered == nil || resp.Metered.CostMicrocredits != 425280 || resp.Metered.Pool != 19999 {
		t.Errorf("metered = %+v", resp.Metered)
	}
	if resp.Usage.PromptTokensDetails.CachedTokens != 8704 {
		t.Errorf("usage = %+v", resp.Usage)
	}
	if len(resp.Marketplaces) != 1 || resp.Marketplaces[0] != "clinic" {
		t.Errorf("marketplaces = %v", resp.Marketplaces)
	}

	req := fs.Last()
	for k, want := range map[string]string{
		"Authorization":     "Bearer " + companyKey,
		"X-Plexon-Handle":   "cust-4821",
		"X-Plexon-Group":    "staff",
		"X-Plexon-Customer": "order+77",
		"Content-Type":      "application/json",
	} {
		if got := req.Header.Get(k); got != want {
			t.Errorf("header %s = %q, want %q", k, got, want)
		}
	}
	want := `{"flags":{"mode":"ask","disable_system_prompts":true},"messages":[{"role":"user","content":"Hi"}],"provider":{"name":"plexon","model":"plexon-1.0"},"persona_system_prompt":"You are the help desk of Acme Bakery.","custom_system_prompts":"Acme Bakery opens at 7:00.","system_info":{"date_time":"2026-11-27"}}`
	if string(req.Body) != want {
		t.Errorf("body:\n got %s\nwant %s", req.Body, want)
	}
}

func TestChatStreamGathersTheTurn(t *testing.T) {
	c, fs := newClient(t, companyKey)
	fs.On("POST /api/v1/chat", fakeserver.Stream(bakeryStream...))

	s, err := c.Account("cust-4821").ChatStream(context.Background(), plexon.ChatRequest{Messages: []plexon.Message{plexon.UserText("Give me one name for a bakery.")}})
	if err != nil {
		t.Fatal(err)
	}
	var pieces []string
	var types []plexon.ChatEventType
	for ev, err := range s.All() {
		if err != nil {
			t.Fatal(err)
		}
		types = append(types, ev.Type)
		if ev.Type == plexon.ChatContent {
			pieces = append(pieces, ev.Text)
		}
	}
	if got := strings.Join(pieces, "|"); got != `"Crumb & K|ettle"` {
		t.Errorf("pieces = %s", got)
	}
	if len(types) != 5 { // reasoning, content, content, usage, metered: service_tier is skipped
		t.Errorf("event types = %v", types)
	}
	resp := s.Response()
	if resp.Response != `"Crumb & Kettle"` || resp.Reasoning != "A short name." {
		t.Errorf("response = %q, reasoning = %q", resp.Response, resp.Reasoning)
	}
	if resp.Usage.TotalTokens != 8819 || resp.Metered.Pool != 19732 {
		t.Errorf("usage = %+v metered = %+v", resp.Usage, resp.Metered)
	}
	if got := s.Marketplaces(); len(got) != 2 || got[0] != "alpha" {
		t.Errorf("marketplaces = %v", got)
	}
	if body := fs.Last().JSON(t); body["stream"] != true {
		t.Errorf("stream was not asked for: %v", body)
	}
}

func TestChatStreamStripsAMarkerSplitAcrossPieces(t *testing.T) {
	c, fs := newClient(t, companyKey)
	fs.On("POST /api/v1/chat", fakeserver.Stream(
		`data:{"type":"content","content":"<final>tr"}`,
		`data:{"type":"content","content":"ue</final>\nHel"}`,
		`data:{"type":"content","content":"lo"}`,
		`data:[DONE]`,
	))
	s, err := c.Account("a").ChatStream(context.Background(), plexon.ChatRequest{Messages: []plexon.Message{plexon.UserText("x")}})
	if err != nil {
		t.Fatal(err)
	}
	resp, err := s.Collect()
	if err != nil {
		t.Fatal(err)
	}
	if resp.Response != "Hello" {
		t.Errorf("response = %q", resp.Response)
	}
}

func TestChatStreamRebuildsToolCalls(t *testing.T) {
	c, fs := newClient(t, companyKey)
	fs.On("POST /api/v1/chat", fakeserver.Stream(
		`data:{"type":"tool_call","tool_id":"call_a","name":"get_weather","args":"{\"city\":"}`,
		`data:{"type":"tool_call","tool_id":"call_b","name":"get_time","args":"{}"}`,
		`data:{"type":"tool_call","tool_id":"call_a","name":"get_weather","args":"\"Athens\"}"}`,
		`data:{"type":"reasoning_items","reasoning_items":[{"id":"r1"}]}`,
		`data:[DONE]`,
	))
	tool := plexon.Tool{Name: "get_weather", Description: "The weather in a city.", InputSchema: json.RawMessage(`{"type":"object"}`)}
	s, err := c.Account("a").ChatStream(context.Background(), plexon.ChatRequest{
		Messages: []plexon.Message{plexon.UserText("Weather?")}, Tools: []plexon.Tool{tool}, ToolChoice: plexon.ToolChoiceRequired,
	})
	if err != nil {
		t.Fatal(err)
	}
	resp, err := s.Collect()
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.ToolCalls) != 2 {
		t.Fatalf("tool calls = %+v", resp.ToolCalls)
	}
	var args struct{ City string }
	if err := resp.ToolCalls[0].DecodeArguments(&args); err != nil || args.City != "Athens" {
		t.Errorf("arguments = %q (%v)", resp.ToolCalls[0].Function.Arguments, err)
	}
	if resp.ToolCalls[0].Type != "function" || resp.ToolCalls[1].ID != "call_b" {
		t.Errorf("tool calls = %+v", resp.ToolCalls)
	}

	// The follow-up turn sends the assistant message and the tool result.
	msg := resp.Message()
	b, _ := json.Marshal([]plexon.Message{msg, plexon.ToolResult(resp.ToolCalls[0], "18C")})
	want := `[{"role":"assistant","tool_calls":[{"id":"call_a","type":"function","function":{"name":"get_weather","arguments":"{\"city\":\"Athens\"}"}},{"id":"call_b","type":"function","function":{"name":"get_time","arguments":"{}"}}],"reasoning_items":[{"id":"r1"}]},{"role":"tool","content":"18C","name":"get_weather","tool_call_id":"call_a"}]`
	if string(b) != want {
		t.Errorf("messages:\n got %s\nwant %s", b, want)
	}
	body := fs.Last().JSON(t)
	if body["tool_choice"] != "required" || len(body["mcp_tools"].([]any)) != 1 {
		t.Errorf("tools were not sent: %v", body)
	}
}

func TestChatStreamErrorAfterItOpened(t *testing.T) {
	c, fs := newClient(t, companyKey)
	fs.On("POST /api/v1/chat", fakeserver.Stream(
		`data:{"type":"content","content":"Half an ans"}`,
		`data:{"type":"metered","metered":{"cost":0,"cost_microcredits":90000,"rate_card":"peak","purchased":0}}`,
		`data:{"type":"error","error":"The model stopped answering.","kind":"server_restarting","status":503,"retry_after":1,"is_done":true}`,
	))
	s, err := c.Account("a").ChatStream(context.Background(), plexon.ChatRequest{Messages: []plexon.Message{plexon.UserText("x")}})
	if err != nil {
		t.Fatal(err)
	}
	resp, err := s.Collect()
	if !errors.Is(err, plexon.ErrServerRestarting) {
		t.Fatalf("err = %v", err)
	}
	var pe *plexon.Error
	if !errors.As(err, &pe) || !pe.InStream || pe.Status != 503 || pe.RetryAfter != time.Second || pe.Message != "The model stopped answering." {
		t.Errorf("error = %+v", pe)
	}
	if resp.Response != "Half an ans" || resp.Metered == nil || resp.Metered.CostMicrocredits != 90000 {
		t.Errorf("the part that arrived was lost: %+v", resp)
	}
}

func TestStreamCutWithoutDone(t *testing.T) {
	c, fs := newClient(t, companyKey)
	fs.On("POST /api/v1/chat", fakeserver.Stream(`data:{"type":"content","content":"Half"}`))
	s, err := c.Account("a").ChatStream(context.Background(), plexon.ChatRequest{Messages: []plexon.Message{plexon.UserText("x")}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Collect(); !errors.Is(err, plexon.ErrStreamCut) {
		t.Fatalf("err = %v, want ErrStreamCut", err)
	}
}

func TestStreamIdleTimeout(t *testing.T) {
	c, fs := newClient(t, companyKey, plexon.WithIdleTimeout(150*time.Millisecond))
	fs.On("POST /api/v1/chat", fakeserver.StreamWith(func(r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(5 * time.Second):
		}
	}, `data:{"type":"content","content":"Half"}`))
	s, err := c.Account("a").ChatStream(context.Background(), plexon.ChatRequest{Messages: []plexon.Message{plexon.UserText("x")}})
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if _, err := s.Collect(); !errors.Is(err, plexon.ErrIdleTimeout) {
		t.Fatalf("err = %v, want ErrIdleTimeout", err)
	}
	if time.Since(start) > 3*time.Second {
		t.Errorf("the idle timeout took %v", time.Since(start))
	}
}

func TestStreamContextCancel(t *testing.T) {
	c, fs := newClient(t, companyKey)
	fs.On("POST /api/v1/chat", fakeserver.StreamWith(func(r *http.Request) { <-r.Context().Done() }, `data:{"type":"content","content":"Half"}`))
	ctx, cancel := context.WithCancel(context.Background())
	s, err := c.Account("a").ChatStream(ctx, plexon.ChatRequest{Messages: []plexon.Message{plexon.UserText("x")}})
	if err != nil {
		t.Fatal(err)
	}
	if !s.Next() {
		t.Fatal(s.Err())
	}
	cancel()
	if s.Next() || !errors.Is(s.Err(), context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", s.Err())
	}
}

func TestSummarizerAnswersWholeOnAStream(t *testing.T) {
	c, fs := newClient(t, companyKey)
	fs.On("POST /api/v1/chat", fakeserver.JSON(200, `{"success":true,"response":"A summary."}`))
	s, err := c.Account("a").ChatStream(context.Background(), plexon.ChatRequest{Mode: plexon.ModeSummarizer, Messages: []plexon.Message{plexon.UserText("x")}})
	if err != nil {
		t.Fatal(err)
	}
	resp, err := s.Collect()
	if err != nil || resp.Response != "A summary." || resp.Metered != nil {
		t.Fatalf("resp = %+v err = %v", resp, err)
	}
}

func TestErrorsBeforeTheStream(t *testing.T) {
	c, fs := newClient(t, companyKey)
	fs.On("POST /api/v1/chat",
		fakeserver.Error(402, "credits_exhausted", "Your credits and the company pool cannot pay for this call."),
		fakeserver.Error(429, "processing_failed", "The model is busy.", "Retry-After: 20"),
		fakeserver.JSON(429, `{"error":"daily_limit_exceeded","message":"Three pictures failed today.","code":429,"window":"24h","resets_at":"2026-11-29T00:00:00Z"}`),
		fakeserver.Text(502, "bad gateway"),
	)
	acct := c.Account("a")
	req := plexon.ChatRequest{Messages: []plexon.Message{plexon.UserText("x")}}

	_, err := acct.ChatStream(context.Background(), req)
	var pe *plexon.Error
	if !errors.Is(err, plexon.ErrCreditsExhausted) || !errors.As(err, &pe) || pe.Status != 402 || pe.InStream || pe.Retryable() {
		t.Fatalf("err = %#v", err)
	}
	if errors.Is(err, plexon.ErrCreditsInUse) {
		t.Error("an error matched another key")
	}

	_, err = acct.Chat(context.Background(), req)
	if !errors.As(err, &pe) || pe.Key != plexon.KeyProcessingFailed || pe.RetryAfter != 20*time.Second || !pe.Retryable() {
		t.Fatalf("err = %#v", err)
	}

	_, err = acct.Chat(context.Background(), req)
	if !errors.Is(err, plexon.ErrDailyLimit) || !errors.As(err, &pe) || pe.Window != "24h" || pe.ResetsAt.IsZero() {
		t.Fatalf("err = %#v", err)
	}

	_, err = acct.Chat(context.Background(), req)
	if !errors.As(err, &pe) || pe.Status != 502 || pe.Key != "" || pe.Message != "bad gateway" {
		t.Fatalf("err = %#v", err)
	}
}

func TestMistakesAreRefusedBeforeARequest(t *testing.T) {
	company, fs := newClient(t, companyKey)
	user := plexon.New(userKey, plexon.WithBaseURL(fs.URL))
	ctx := context.Background()
	req := plexon.ChatRequest{Messages: []plexon.Message{plexon.UserText("x")}}

	if _, err := company.Account("has space").Chat(ctx, req); !errors.Is(err, plexon.ErrInvalidHandle) {
		t.Errorf("bad handle: %v", err)
	}
	if _, err := company.Account(strings.Repeat("a", 129)).Balance(ctx); !errors.Is(err, plexon.ErrInvalidHandle) {
		t.Errorf("long handle: %v", err)
	}
	if _, err := company.Account("a", plexon.WithCustomer("é")).ChatStream(ctx, req); !errors.Is(err, plexon.ErrInvalidHandle) {
		t.Errorf("bad customer: %v", err)
	}
	if _, err := company.Self().Chat(ctx, req); !errors.Is(err, plexon.ErrWrongKey) {
		t.Errorf("Self with a company key: %v", err)
	}
	if _, err := user.Account("a").Chat(ctx, req); !errors.Is(err, plexon.ErrWrongKey) {
		t.Errorf("Account with a user key: %v", err)
	}
	if _, err := user.Company(ctx); !errors.Is(err, plexon.ErrWrongKey) {
		t.Errorf("Company with a user key: %v", err)
	}
	if _, _, err := company.Account("a").HistoryPage(ctx, plexon.HistoryQuery{}); !errors.Is(err, plexon.ErrWrongKey) {
		t.Errorf("own ledger with a company key: %v", err)
	}
	if _, err := company.Account("a").Chat(ctx, plexon.ChatRequest{}); err == nil {
		t.Error("a chat with no messages was sent")
	}
	if n := len(fs.Requests()); n != 0 {
		t.Errorf("%d requests were sent", n)
	}
}

func TestUserKeySendsNoAccountHeaders(t *testing.T) {
	c, fs := newClient(t, userKey)
	fs.On("POST /api/v1/chat", fakeserver.JSON(200, `{"success":true,"response":"Hi"}`))
	if _, err := c.Self().Chat(context.Background(), plexon.ChatRequest{Messages: []plexon.Message{plexon.UserText("x")}}); err != nil {
		t.Fatal(err)
	}
	if ua := fs.Last().Header.Get("User-Agent"); ua != "plexon-go/"+plexon.Version || plexon.Version == "" {
		t.Errorf("User-Agent = %q, Version = %q", ua, plexon.Version)
	}
	if h := fs.Last().Header; h.Get("X-Plexon-Handle") != "" || h.Get("Authorization") != "Bearer "+userKey {
		t.Errorf("headers = %v", h)
	}
}

func TestContentReadsEveryShape(t *testing.T) {
	var msgs []plexon.Message
	in := `[{"role":"assistant","content":null,"tool_calls":[{"id":"c","type":"function","function":{"name":"f","arguments":"{}"}}]},
	        {"role":"user","content":"plain"},
	        {"role":"user","content":[{"type":"text","text":"Describe"},{"type":"image_url","image_url":{"url":"data:image/png;base64,AA=="}}]}]`
	if err := json.Unmarshal([]byte(in), &msgs); err != nil {
		t.Fatal(err)
	}
	if !msgs[0].Content.IsZero() || msgs[1].Content.Text != "plain" || len(msgs[2].Content.Parts) != 2 || msgs[2].Content.String() != "Describe" {
		t.Errorf("messages = %+v", msgs)
	}
	b, _ := json.Marshal(plexon.UserParts(plexon.TextPart("Describe"), plexon.ImagePart(plexon.DataURI("image/png", []byte{0}))))
	want := `{"role":"user","content":[{"type":"text","text":"Describe"},{"type":"image_url","image_url":{"url":"data:image/png;base64,AA=="}}]}`
	if string(b) != want {
		t.Errorf("got %s", b)
	}
}

func TestConversationRollsBack(t *testing.T) {
	var conv plexon.Conversation
	conv.Add(plexon.UserText("one"), plexon.AssistantText("two"))
	mark := conv.Len()
	conv.Add(plexon.UserText("three"))
	got := conv.Messages()
	got[0].Role = "changed"
	conv.Truncate(mark)
	if msgs := conv.Messages(); len(msgs) != 2 || msgs[0].Role != plexon.RoleUser {
		t.Errorf("messages = %+v", msgs)
	}
	conv.Reset()
	if conv.Len() != 0 {
		t.Error("reset left messages")
	}
}

func chatOnce(t *testing.T, c *plexon.Client) *plexon.ChatStream {
	t.Helper()
	s, err := c.Account("a").ChatStream(context.Background(), plexon.ChatRequest{Messages: []plexon.Message{plexon.UserText("x")}})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestStreamLostConnectionIsACut(t *testing.T) {
	c, fs := newClient(t, companyKey)
	fs.On("POST /api/v1/chat", fakeserver.StreamWith(func(r *http.Request) {
		panic(http.ErrAbortHandler) // drops the connection with the chunked body unfinished
	}, `data:{"type":"content","content":"Half"}`))
	resp, err := chatOnce(t, c).Collect()
	if !errors.Is(err, plexon.ErrStreamCut) {
		t.Fatalf("err = %v, want ErrStreamCut", err)
	}
	if resp.Response != "Half" {
		t.Errorf("the part that arrived was lost: %q", resp.Response)
	}
}

func TestStreamCutInTheMiddleOfALineIsACut(t *testing.T) {
	c, fs := newClient(t, companyKey)
	fs.On("POST /api/v1/chat", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data:{\"type\":\"content\",\"content\":\"Hello\"}\n\ndata:{\"type\":\"content\",\"content\":\"wor"))
	})
	resp, err := chatOnce(t, c).Collect()
	if !errors.Is(err, plexon.ErrStreamCut) {
		t.Fatalf("err = %v, want ErrStreamCut", err)
	}
	if resp.Response != "Hello" {
		t.Errorf("response = %q", resp.Response)
	}
}

// The idle timeout is about a silent server. A caller that is slow between
// two reads, with events waiting for it, has not met a silent server.
func TestIdleTimeoutIgnoresASlowReader(t *testing.T) {
	c, fs := newClient(t, companyKey, plexon.WithIdleTimeout(300*time.Millisecond))
	fs.On("POST /api/v1/chat", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		for range 8 {
			_, _ = w.Write([]byte("data:{\"type\":\"content\",\"content\":\"a\"}\n\n"))
			w.(http.Flusher).Flush()
			time.Sleep(100 * time.Millisecond)
		}
		_, _ = w.Write([]byte("data:[DONE]\n\n"))
	})
	s := chatOnce(t, c)
	defer s.Close()
	n := 0
	for s.Next() {
		if n++; n == 1 {
			time.Sleep(700 * time.Millisecond)
		}
	}
	if err := s.Err(); err != nil || n != 8 {
		t.Fatalf("read %d events, err = %v", n, err)
	}
}

func TestChatStreamEmitsAReplyThatLooksLikeTheMarkersStart(t *testing.T) {
	c, fs := newClient(t, companyKey)
	fs.On("POST /api/v1/chat", fakeserver.Stream(`data:{"type":"content","content":"<fin"}`, `data:[DONE]`))
	s := chatOnce(t, c)
	var got []string
	for ev, err := range s.All() {
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, ev.Text)
	}
	if len(got) != 1 || got[0] != "<fin" || s.Response().Response != "<fin" {
		t.Errorf("events = %q, response = %q", got, s.Response().Response)
	}
}

func TestChatStreamTrimsAfterAMarkerThatEndsAPiece(t *testing.T) {
	c, fs := newClient(t, companyKey)
	fs.On("POST /api/v1/chat", fakeserver.Stream(`data:{"type":"content","content":"<final>true</final>"}`, `data:{"type":"content","content":"\n"}`, `data:{"type":"content","content":"\nHello\n"}`, `data:[DONE]`))
	resp, err := chatOnce(t, c).Collect()
	if err != nil || resp.Response != "Hello\n" {
		t.Fatalf("response = %q, err = %v", resp.Response, err)
	}
}

func TestChatStreamWholeAnswerKeepsReasoningAndWindow(t *testing.T) {
	c, fs := newClient(t, companyKey)
	fs.On("POST /api/v1/chat", fakeserver.JSON(200, `{"success":true,"response":"A summary.","reasoning":"because","context_window":180000}`))
	resp, err := chatOnce(t, c).Collect()
	if err != nil || resp.Reasoning != "because" || resp.ContextWindow != 180000 {
		t.Fatalf("resp = %+v err = %v", resp, err)
	}
}

func TestChatStreamUsageCarriesTheContextWindow(t *testing.T) {
	c, fs := newClient(t, companyKey)
	fs.On("POST /api/v1/chat", fakeserver.Stream(`data:{"type":"usage","usage":{"prompt_tokens":10,"completion_tokens":2,"total_tokens":12},"context_window":180000}`, `data:[DONE]`))
	resp, err := chatOnce(t, c).Collect()
	if err != nil || resp.ContextWindow != 180000 || resp.Usage.TotalTokens != 12 {
		t.Fatalf("resp = %+v err = %v", resp, err)
	}
}

func TestToolCallPieceWithNoIDJoinsTheLastCall(t *testing.T) {
	c, fs := newClient(t, companyKey)
	fs.On("POST /api/v1/chat", fakeserver.Stream(
		`data:{"type":"tool_call","tool_id":"call_1","name":"get_weather","args":"{\"city\":"}`,
		`data:{"type":"tool_call","tool_id":"","name":"","args":"\"Athens\"}"}`,
		`data:[DONE]`))
	resp, err := chatOnce(t, c).Collect()
	if err != nil || len(resp.ToolCalls) != 1 || resp.ToolCalls[0].Function.Arguments != `{"city":"Athens"}` {
		t.Fatalf("tool calls = %+v err = %v", resp.ToolCalls, err)
	}
}

func TestMeteredCreditsOnANilCharge(t *testing.T) {
	var resp plexon.ChatResponse // a summarizer answer carries no charge
	if got := resp.Metered.Credits(); got != 0 {
		t.Errorf("credits = %v", got)
	}
}

type discardLogger struct{}

func (discardLogger) Debugf(string, ...any) {}

// Debug output must not hold a stream back: the first event arrives while the
// server still has the stream open (kataras/httpclient v0.2.1).
func TestDebugOptionDoesNotHoldAStream(t *testing.T) {
	c, fs := newClient(t, companyKey, plexon.WithHTTPOptions(httpclient.Debug(discardLogger{})))
	release := make(chan struct{})
	defer close(release)
	fs.On("POST /api/v1/chat", fakeserver.StreamWith(func(r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}, `data:{"type":"content","content":"first"}`))

	got := make(chan string, 1)
	go func() {
		s, err := c.Account("a").ChatStream(context.Background(), plexon.ChatRequest{Messages: []plexon.Message{plexon.UserText("x")}})
		if err != nil {
			got <- err.Error()
			return
		}
		defer s.Close()
		if s.Next() {
			got <- s.Event().Text
			return
		}
		got <- fmt.Sprint(s.Err())
	}()
	select {
	case text := <-got:
		if text != "first" {
			t.Fatalf("got %q", text)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the first event did not arrive while the stream was open")
	}
}
