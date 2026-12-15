package plexon_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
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
	if len(types) != 5 { // reasoning, content, content, usage, metered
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

// A frame of a type the library does not know is skipped, and so is a member
// it does not know; older servers sent service_tier as both. A client may meet
// an older server or a frame added after its release, and the answer must
// still come out whole.
func TestChatStreamSkipsAFrameOfATypeItDoesNotKnow(t *testing.T) {
	c, fs := newClient(t, companyKey)
	fs.On("POST /api/v1/chat", fakeserver.Stream(
		`data:{"type":"content","content":"\"Crumb & Kettle\"","is_done":false,"service_tier":"premium"}`,
		`data:{"type":"usage","content":"","is_done":false,"usage":{"prompt_tokens":8796,"completion_tokens":23,"total_tokens":8819}}`,
		`data:{"type":"service_tier","content":"","tool_id":"","name":"","args":"","error":"","is_done":false,"service_tier":"premium"}`,
		`data:{"type":"metered","content":"","is_done":false,"metered":{"cost":0,"cost_microcredits":161760,"rate_card":"peak","included_used":0,"included_limit":0,"purchased":0,"pool":19732}}`,
		`data:[DONE]`,
	))

	s, err := c.Account("cust-4821").ChatStream(context.Background(), plexon.ChatRequest{Messages: []plexon.Message{plexon.UserText("Give me one name for a bakery.")}})
	if err != nil {
		t.Fatal(err)
	}
	var types []plexon.ChatEventType
	for ev, err := range s.All() {
		if err != nil {
			t.Fatal(err)
		}
		types = append(types, ev.Type)
	}
	if want := []plexon.ChatEventType{plexon.ChatContent, plexon.ChatUsage, plexon.ChatMetered}; !reflect.DeepEqual(types, want) {
		t.Errorf("event types = %v, want %v", types, want)
	}
	resp := s.Response()
	if resp.Response != `"Crumb & Kettle"` || resp.Usage.TotalTokens != 8819 || resp.Metered == nil || resp.Metered.Pool != 19732 {
		t.Errorf("response = %q usage = %+v metered = %+v", resp.Response, resp.Usage, resp.Metered)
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

// A streamed call by key that Plexon could not answer ends with an error
// event of kind processing_failed: every model's reply was refused, or every
// model was busy. Both frames are the server's bytes. The same turn may be
// sent again, so the error is retryable, and it came after the stream opened.
func TestChatStreamProcessingFailedIsRetryable(t *testing.T) {
	for _, tc := range []struct {
		name, frame, message string
		status               int
		retryAfter           time.Duration
	}{
		{
			"not answered",
			`data:{"type":"error","error":"Plexon could not answer this request. Try again in a few minutes.","kind":"processing_failed","is_done":true}`,
			"Plexon could not answer this request. Try again in a few minutes.", 0, 0,
		},
		{
			"busy",
			`data:{"type":"error","error":"Plexon is busy right now. Try again in a few minutes.","kind":"processing_failed","status":429,"retry_after":20,"is_done":true}`,
			"Plexon is busy right now. Try again in a few minutes.", 429, 20 * time.Second,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, fs := newClient(t, companyKey)
			fs.On("POST /api/v1/chat", fakeserver.Stream(tc.frame))
			s, err := c.Account("a").ChatStream(context.Background(), plexon.ChatRequest{Messages: []plexon.Message{plexon.UserText("x")}})
			if err != nil {
				t.Fatal(err)
			}
			_, err = s.Collect()
			if !errors.Is(err, plexon.ErrProcessingFailed) {
				t.Fatalf("err = %v", err)
			}
			pe, ok := errors.AsType[*plexon.Error](err)
			if !ok || pe.Key != plexon.KeyProcessingFailed || !pe.Retryable() || !pe.InStream ||
				pe.Status != tc.status || pe.RetryAfter != tc.retryAfter || pe.Message != tc.message {
				t.Errorf("error = %+v, retryable %v", pe, ok && pe.Retryable())
			}
		})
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

// TestChatFailureCharged reads charged off the failure body of a chat call
// that is not streamed. The bodies are the server's, byte for byte. A missing
// key is "unknown", never false, and a key of the wrong type must not cost the
// rest of the body.
func TestChatFailureCharged(t *testing.T) {
	const msg = "Plexon could not answer this request. Try again in a few minutes."
	for name, tc := range map[string]struct {
		body string
		key  plexon.ErrorKey
		want *bool
	}{
		"charged":       {`{"error":"processing_failed","message":"` + msg + `","code":502,"charged":true}` + "\n", plexon.KeyProcessingFailed, new(true)},
		"not charged":   {`{"error":"processing_failed","message":"` + msg + `","code":502,"charged":false}` + "\n", plexon.KeyProcessingFailed, new(false)},
		"unknown":       {`{"error":"processing_failed","message":"` + msg + `","code":502}` + "\n", plexon.KeyProcessingFailed, nil},
		"summary":       {`{"error":"api_error_summarizer","message":"` + msg + `","code":502,"charged":false}` + "\n", plexon.KeySummarizerFailed, new(false)},
		"null":          {`{"error":"processing_failed","message":"` + msg + `","code":502,"charged":null}` + "\n", plexon.KeyProcessingFailed, nil},
		"not a boolean": {`{"error":"processing_failed","message":"` + msg + `","code":502,"charged":"yes"}` + "\n", plexon.KeyProcessingFailed, nil},
	} {
		t.Run(name, func(t *testing.T) {
			c, fs := newClient(t, companyKey)
			fs.On("POST /api/v1/chat", fakeserver.JSON(502, tc.body))
			_, err := c.Account("a").Chat(context.Background(), plexon.ChatRequest{Messages: []plexon.Message{plexon.UserText("x")}})
			var pe *plexon.Error
			if !errors.As(err, &pe) || pe.Key != tc.key || pe.Message != msg || pe.Status != 502 {
				t.Fatalf("err = %#v", err)
			}
			switch {
			case tc.want == nil && pe.Charged != nil:
				t.Errorf("Charged = %v, want nil", *pe.Charged)
			case tc.want != nil && pe.Charged == nil:
				t.Errorf("Charged = nil, want %v", *tc.want)
			case tc.want != nil && *pe.Charged != *tc.want:
				t.Errorf("Charged = %v, want %v", *pe.Charged, *tc.want)
			}
		})
	}
}

// TestChatStreamErrorCharged pins that the library reads charged off a
// stream's error event. The frames are the server's, byte for byte: on a chat
// stream by key the member comes right before is_done. A server_restarting
// event never carries it, and neither does an older server's error event, so
// both must leave Charged nil. The error is read both ways a caller reads a
// stream: through Collect and through the Next loop and Err.
func TestChatStreamErrorCharged(t *testing.T) {
	const msg = "Plexon could not answer this request. Try again in a few minutes."
	const restarting = "Plexon is updating. Try again in a moment."
	const rejected = "The model refused this request as it was sent. Change what you sent and try again."
	for name, tc := range map[string]struct {
		frame   string
		key     plexon.ErrorKey
		message string
		want    *bool
	}{
		"charged":     {`data:{"type":"error","error":"` + msg + `","kind":"processing_failed","status":502,"charged":true,"is_done":true}`, plexon.KeyProcessingFailed, msg, new(true)},
		"not charged": {`data:{"type":"error","error":"` + msg + `","kind":"processing_failed","charged":false,"is_done":true}`, plexon.KeyProcessingFailed, msg, new(false)},
		"rejected":    {`data:{"type":"error","error":"` + rejected + `","kind":"provider_rejected","status":400,"charged":false,"is_done":true}`, plexon.KeyProviderRejected, rejected, new(false)},
		"restarting":  {`data:{"type":"error","error":"` + restarting + `","kind":"server_restarting","status":503,"is_done":true}`, plexon.KeyServerRestarting, restarting, nil},
		"absent":      {`data:{"type":"error","error":"` + msg + `","kind":"processing_failed","status":502,"is_done":true}`, plexon.KeyProcessingFailed, msg, nil},
	} {
		check := func(t *testing.T, err error) {
			t.Helper()
			var pe *plexon.Error
			if !errors.As(err, &pe) || !pe.InStream || pe.Key != tc.key || pe.Message != tc.message {
				t.Fatalf("err = %#v", err)
			}
			switch {
			case tc.want == nil && pe.Charged != nil:
				t.Errorf("Charged = %v, want nil", *pe.Charged)
			case tc.want != nil && pe.Charged == nil:
				t.Errorf("Charged = nil, want %v", *tc.want)
			case tc.want != nil && *pe.Charged != *tc.want:
				t.Errorf("Charged = %v, want %v", *pe.Charged, *tc.want)
			}
		}
		open := func(t *testing.T) *plexon.ChatStream {
			c, fs := newClient(t, companyKey)
			fs.On("POST /api/v1/chat", fakeserver.Stream(tc.frame))
			s, err := c.Account("a").ChatStream(context.Background(), plexon.ChatRequest{Messages: []plexon.Message{plexon.UserText("x")}})
			if err != nil {
				t.Fatal(err)
			}
			return s
		}
		t.Run(name+"/collect", func(t *testing.T) {
			_, err := open(t).Collect()
			check(t, err)
		})
		t.Run(name+"/next", func(t *testing.T) {
			s := open(t)
			defer s.Close()
			for s.Next() {
			}
			check(t, s.Err())
		})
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

// fixture reads one of the server's pinned web tool answers under testdata/:
// a JSON array, of frames in order for a stream, of one answer for a plain
// call. Each element comes back compacted onto one line.
func fixture(t *testing.T, name string) []string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	var raw []json.RawMessage
	if err := json.Unmarshal(b, &raw); err != nil {
		t.Fatal(err)
	}
	out := make([]string, len(raw))
	for i, r := range raw {
		var buf bytes.Buffer
		if err := json.Compact(&buf, r); err != nil {
			t.Fatal(err)
		}
		out[i] = buf.String()
	}
	return out
}

// streamFixture answers a stream fixture as event lines, closed well.
func streamFixture(t *testing.T, name string) []string {
	t.Helper()
	var lines []string
	for _, f := range fixture(t, name) {
		lines = append(lines, "data:"+f)
	}
	return append(lines, "data:[DONE]")
}

func TestChatSendsWebToolsOnlyWhenAsked(t *testing.T) {
	c, fs := newClient(t, companyKey)
	fs.On("POST /api/v1/chat", fakeserver.JSON(200, `{"success":true,"response":"Hi"}`))
	acct := c.Account("a")
	for _, tc := range []struct {
		web  *plexon.WebTools
		want string // the web_tools value, "" for none
	}{
		{nil, ""},
		{&plexon.WebTools{}, ""},
		{&plexon.WebTools{Search: true}, `{"search":true}`},
		{&plexon.WebTools{ReadURLs: true}, `{"read_urls":true}`},
		{&plexon.WebTools{Search: true, ReadURLs: true, Deep: true}, `{"search":true,"read_urls":true,"deep":true}`},
		{&plexon.WebTools{Deep: true}, `{"deep":true}`}, // the server's refusal is the contract, not the client's
	} {
		if _, err := acct.Chat(context.Background(), plexon.ChatRequest{Messages: []plexon.Message{plexon.UserText("x")}, WebTools: tc.web}); err != nil {
			t.Fatal(err)
		}
		var body map[string]json.RawMessage
		if err := json.Unmarshal(fs.Last().Body, &body); err != nil {
			t.Fatal(err)
		}
		if got := string(body["web_tools"]); got != tc.want {
			t.Errorf("WebTools %+v sent web_tools %q, want %q", tc.web, got, tc.want)
		}
	}
	want := `{"flags":{"mode":"ask"},"messages":[{"role":"user","content":"x"}],"provider":{"name":"plexon","model":"plexon-1.0"},"web_tools":{"search":true,"read_urls":true,"deep":true}}`
	_, _ = acct.Chat(context.Background(), plexon.ChatRequest{Messages: []plexon.Message{plexon.UserText("x")}, WebTools: &plexon.WebTools{Search: true, ReadURLs: true, Deep: true}})
	if got := string(fs.Last().Body); got != want {
		t.Errorf("body:\n got %s\nwant %s", got, want)
	}
}

// answerSchema is the schema of the C# library's tests, kept raw so its key
// order reaches the wire as written.
var answerSchema = json.RawMessage(`{"type":"object","properties":{"ok":{"type":"boolean"}},"required":["ok"]}`)

var weatherTool = plexon.Tool{Name: "get_weather", Description: "The weather in a city.", InputSchema: json.RawMessage(`{"type":"object"}`)}

// The bodies are the ones the C# library's tests assert, byte for byte. The
// format delivery is set where the default would send the answer tool; the
// clinical model gets the format under auto.
func TestChatSendsResponseFormatAndToolChoiceNone(t *testing.T) {
	notStrict := asFormat(plexon.JSONSchema("answer", answerSchema))
	notStrict.Strict = false
	for name, tc := range map[string]struct {
		req  plexon.ChatRequest
		want string
	}{
		"strict by default": {
			plexon.ChatRequest{ResponseFormat: asFormat(plexon.JSONSchema("answer", answerSchema))},
			`{"flags":{"mode":"ask"},"messages":[{"role":"user","content":"x"}],"provider":{"name":"plexon","model":"plexon-1.0"},"response_format":{"type":"json_schema","json_schema":{"name":"answer","schema":{"type":"object","properties":{"ok":{"type":"boolean"}},"required":["ok"]},"strict":true}}}`,
		},
		"strict false": {
			plexon.ChatRequest{ResponseFormat: notStrict},
			`{"flags":{"mode":"ask"},"messages":[{"role":"user","content":"x"}],"provider":{"name":"plexon","model":"plexon-1.0"},"response_format":{"type":"json_schema","json_schema":{"name":"answer","schema":{"type":"object","properties":{"ok":{"type":"boolean"}},"required":["ok"]},"strict":false}}}`,
		},
		"with a tool": {
			plexon.ChatRequest{Tools: []plexon.Tool{weatherTool}, ResponseFormat: asFormat(plexon.JSONSchema("answer", answerSchema))},
			`{"flags":{"mode":"ask"},"messages":[{"role":"user","content":"x"}],"provider":{"name":"plexon","model":"plexon-1.0"},"mcp_tools":[{"name":"get_weather","description":"The weather in a city.","inputSchema":{"type":"object"}}],"response_format":{"type":"json_schema","json_schema":{"name":"answer","schema":{"type":"object","properties":{"ok":{"type":"boolean"}},"required":["ok"]},"strict":true}}}`,
		},
		"tool choice none": {
			plexon.ChatRequest{Tools: []plexon.Tool{weatherTool}, ToolChoice: plexon.ToolChoiceNone},
			`{"flags":{"mode":"ask"},"messages":[{"role":"user","content":"x"}],"provider":{"name":"plexon","model":"plexon-1.0"},"mcp_tools":[{"name":"get_weather","description":"The weather in a city.","inputSchema":{"type":"object"}}],"tool_choice":"none"}`,
		},
		"no response format": {
			plexon.ChatRequest{},
			`{"flags":{"mode":"ask"},"messages":[{"role":"user","content":"x"}],"provider":{"name":"plexon","model":"plexon-1.0"}}`,
		},
		"after web tools, on the clinical model": {
			plexon.ChatRequest{Model: plexon.ModelClinical, WebTools: &plexon.WebTools{Search: true}, ResponseFormat: plexon.JSONSchema("answer", answerSchema)},
			`{"flags":{"mode":"ask"},"messages":[{"role":"user","content":"x"}],"provider":{"name":"plexon","model":"plexon-1.0-clinical"},"web_tools":{"search":true},"response_format":{"type":"json_schema","json_schema":{"name":"answer","schema":{"type":"object","properties":{"ok":{"type":"boolean"}},"required":["ok"]},"strict":true}}}`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			c, fs := newClient(t, companyKey)
			fs.On("POST /api/v1/chat", fakeserver.JSON(200, `{"success":true,"response":"{\"ok\":true}"}`))
			tc.req.Messages = []plexon.Message{plexon.UserText("x")}
			if _, err := c.Account("a").Chat(context.Background(), tc.req); err != nil {
				t.Fatal(err)
			}
			if got := string(fs.Last().Body); got != tc.want {
				t.Errorf("body:\n got %s\nwant %s", got, tc.want)
			}
		})
	}
}

// A schema given as a map, or as any value that encodes to an object, is sent
// as that object, in response_format and as the answer tool's inputSchema.
func TestResponseFormatTakesWhatInputSchemaTakes(t *testing.T) {
	type schema struct {
		Type string `json:"type"`
	}
	for name, s := range map[string]any{
		"map":    map[string]any{"type": "object"},
		"struct": schema{Type: "object"},
		"raw":    json.RawMessage(` { "type" : "object" } `),
	} {
		for _, d := range []plexon.Delivery{plexon.DeliveryFormat, plexon.DeliveryAuto} {
			c, fs := newClient(t, companyKey)
			fs.On("POST /api/v1/chat", fakeserver.JSON(200, `{"success":true,"response":"{}"}`))
			f := plexon.JSONSchema("a-b_C9", s)
			f.Delivery = d
			_, err := c.Account("a").Chat(context.Background(), plexon.ChatRequest{Messages: []plexon.Message{plexon.UserText("x")}, ResponseFormat: f})
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			var body struct {
				ResponseFormat struct {
					JSONSchema struct {
						Schema json.RawMessage `json:"schema"`
					} `json:"json_schema"`
				} `json:"response_format"`
				MCPTools []struct {
					InputSchema json.RawMessage `json:"inputSchema"`
				} `json:"mcp_tools"`
			}
			if err := json.Unmarshal(fs.Last().Body, &body); err != nil {
				t.Fatal(err)
			}
			got := string(body.ResponseFormat.JSONSchema.Schema)
			if d == plexon.DeliveryAuto && len(body.MCPTools) == 1 {
				got = string(body.MCPTools[0].InputSchema)
			}
			if got != `{"type":"object"}` {
				t.Errorf("%s, delivery %q: schema %s", name, d, got)
			}
		}
	}
}

func TestResponseFormatMistakesAreRefusedBeforeARequest(t *testing.T) {
	c, fs := newClient(t, companyKey)
	acct := c.Account("a")
	for name, f := range map[string]*plexon.ResponseFormat{
		"empty name":        plexon.JSONSchema("", answerSchema),
		"a space":           plexon.JSONSchema("my answer", answerSchema),
		"a dot":             plexon.JSONSchema("answer.v1", answerSchema),
		"not ASCII":         plexon.JSONSchema("απάντηση", answerSchema),
		"65 characters":     plexon.JSONSchema(strings.Repeat("a", 65), answerSchema),
		"no schema":         plexon.JSONSchema("answer", nil),
		"a nil raw schema":  plexon.JSONSchema("answer", json.RawMessage(nil)),
		"a list":            plexon.JSONSchema("answer", []string{"type"}),
		"a string":          plexon.JSONSchema("answer", "object"),
		"broken JSON":       plexon.JSONSchema("answer", json.RawMessage(`{"type":`)),
		"cannot be encoded": plexon.JSONSchema("answer", func() {}),
		"a raw JSON list":   plexon.JSONSchema("answer", json.RawMessage(`[{}]`)),
		"a zero value":      {},
	} {
		req := plexon.ChatRequest{Messages: []plexon.Message{plexon.UserText("x")}, ResponseFormat: f}
		if _, err := acct.Chat(context.Background(), req); !errors.Is(err, plexon.ErrInvalidResponseFormat) {
			t.Errorf("%s: Chat err = %v", name, err)
		}
		if _, err := acct.ChatStream(context.Background(), req); !errors.Is(err, plexon.ErrInvalidResponseFormat) {
			t.Errorf("%s: ChatStream err = %v", name, err)
		}
	}
	if n := len(fs.Requests()); n != 0 {
		t.Errorf("%d requests were sent", n)
	}
	fs.On("POST /api/v1/chat", fakeserver.JSON(200, `{"success":true,"response":"{\"ok\":true}"}`))
	if _, err := acct.Chat(context.Background(), plexon.ChatRequest{Messages: []plexon.Message{plexon.UserText("x")}, ResponseFormat: plexon.JSONSchema(strings.Repeat("a", 64), answerSchema)}); err != nil {
		t.Errorf("a 64 character name was refused: %v", err)
	}
	if n := len(fs.Requests()); n != 1 {
		t.Errorf("%d requests were sent, want only the one with a good name", n)
	}
}

func TestResponseFormatRefusalsCarryTheirKeys(t *testing.T) {
	for name, tc := range map[string]struct {
		status  int
		key     plexon.ErrorKey
		message string
	}{
		"unsupported":            {400, plexon.KeyResponseFormatUnsupported, "The model behind this call cannot answer in a response_format. Send the call without it."},
		"unsupported with tools": {400, plexon.KeyResponseFormatUnsupported, "The model behind this call cannot answer in a response_format while the call carries mcp_tools. Send one or the other."},
		"with web tools":         {400, plexon.KeyValidationError, "response_format cannot be used together with web_tools. Send one or the other."},
		"clinical not enabled":   {403, plexon.KeyClinicalModelNotEnabled, "The model plexon-1.0-clinical is not turned on for this company. Ask Plexon to turn it on."},
	} {
		t.Run(name, func(t *testing.T) {
			c, fs := newClient(t, companyKey)
			fs.On("POST /api/v1/chat", fakeserver.Error(tc.status, string(tc.key), tc.message))
			req := plexon.ChatRequest{Model: plexon.ModelClinical, Messages: []plexon.Message{plexon.UserText("x")}, ResponseFormat: plexon.JSONSchema("answer", answerSchema)}
			for _, call := range []func() error{
				func() error { _, err := c.Account("a").Chat(context.Background(), req); return err },
				func() error { _, err := c.Account("a").ChatStream(context.Background(), req); return err },
			} {
				var pe *plexon.Error
				if err := call(); !errors.As(err, &pe) || pe.Key != tc.key || pe.Status != tc.status || pe.Message != tc.message || pe.InStream || pe.Retryable() {
					t.Errorf("err = %#v", err)
				}
			}
		})
	}
}

// With the format delivery the document arrives as ordinary content and is
// gathered as it came; Collect checks it against the schema.
func TestChatStreamGathersAJSONAnswer(t *testing.T) {
	c, fs := newClient(t, companyKey)
	fs.On("POST /api/v1/chat", fakeserver.Stream(
		`data:{"type":"content","content":"{\"o"}`,
		`data:{"type":"content","content":"k\": tr"}`,
		`data:{"type":"content","content":"ue}"}`,
		`data:{"type":"usage","usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15}}`,
		`data:[DONE]`))
	s, err := c.Account("a").ChatStream(context.Background(), plexon.ChatRequest{Messages: []plexon.Message{plexon.UserText("x")}, ResponseFormat: asFormat(plexon.JSONSchema("answer", answerSchema))})
	if err != nil {
		t.Fatal(err)
	}
	resp, err := s.Collect()
	if err != nil {
		t.Fatal(err)
	}
	if resp.Response != `{"ok": true}` {
		t.Fatalf("response = %q", resp.Response)
	}
	var doc struct{ OK bool }
	if err := json.Unmarshal([]byte(resp.Response), &doc); err != nil || !doc.OK {
		t.Errorf("document = %+v (%v)", doc, err)
	}
	if body := fs.Last().JSON(t); body["stream"] != true || body["response_format"] == nil {
		t.Errorf("body = %v", body)
	}
}

// webWant is what a web tool turn gathers, as counted in its fixture.
type webWant struct {
	steps, sources, citations int
	searches, pages           int
	searchRequests, fetches   int
}

func checkWebAnswer(t *testing.T, resp *plexon.ChatResponse, want webWant) {
	t.Helper()
	if resp.Web == nil || !resp.Web.Served || resp.Web.Searches != want.searches || resp.Web.Pages != want.pages {
		t.Errorf("web = %+v, want %d searches and %d pages, served", resp.Web, want.searches, want.pages)
	}
	if resp.Usage == nil || resp.Usage.WebSearchRequests != want.searchRequests || resp.Usage.WebFetchRequests != want.fetches {
		t.Errorf("usage = %+v, want %d search and %d fetch requests", resp.Usage, want.searchRequests, want.fetches)
	}
	if len(resp.Sources) != want.sources || len(resp.Citations) != want.citations {
		t.Errorf("%d sources and %d citations, want %d and %d", len(resp.Sources), len(resp.Citations), want.sources, want.citations)
	}
	// Every source of these fixtures happens to carry a title; a read page
	// can also arrive as a link alone (TestChatDecodesALinkOnlySource).
	seen := map[string]bool{}
	for _, s := range resp.Sources {
		if s.URL == "" || s.Title == "" || seen[s.URL] {
			t.Errorf("source %+v has no link, no title as its fixture holds, or is seen twice", s)
		}
		seen[s.URL] = true
	}
	for _, c := range resp.Citations {
		if c.URL == "" || c.CitedText == "" {
			t.Errorf("citation %+v", c)
		}
	}
}

func TestChatDecodesWebToolAnswers(t *testing.T) {
	for name, want := range map[string]webWant{
		"webtools_client_search_plain.json": {sources: 4, citations: 5, searches: 1, searchRequests: 1},
		"webtools_client_read_plain.json":   {sources: 1, pages: 1, fetches: 1},
	} {
		t.Run(name, func(t *testing.T) {
			c, fs := newClient(t, companyKey)
			fs.On("POST /api/v1/chat", fakeserver.JSON(200, fixture(t, name)[0]))
			resp, err := c.Account("a").Chat(context.Background(), plexon.ChatRequest{Messages: []plexon.Message{plexon.UserText("x")}, WebTools: &plexon.WebTools{Search: true, ReadURLs: true}})
			if err != nil {
				t.Fatal(err)
			}
			checkWebAnswer(t, resp, want)
		})
	}
}

func TestChatStreamGathersWebTools(t *testing.T) {
	for name, want := range map[string]webWant{
		"webtools_client_search_stream.json":       {steps: 3, sources: 4, citations: 3, searches: 1, searchRequests: 1},
		"webtools_client_read_stream.json":         {steps: 1, sources: 1, pages: 1, fetches: 1},
		"webtools_client_deep_search_stream.json":  {steps: 5, sources: 5, citations: 1, searches: 2, pages: 3, searchRequests: 2, fetches: 3},
		"webtools_client_find_in_page_stream.json": {steps: 3, sources: 1, citations: 2, pages: 3, fetches: 3},
	} {
		t.Run(name, func(t *testing.T) {
			frames := fixture(t, name)
			c, fs := newClient(t, companyKey)
			fs.On("POST /api/v1/chat", fakeserver.Stream(streamFixture(t, name)...))
			s := chatOnce(t, c)

			// The events the client delivers, in the fixture's order: every
			// frame the client keeps, with its own fields.
			var wantTypes []string
			for _, f := range frames {
				var head struct{ Type, Content, Reasoning string }
				_ = json.Unmarshal([]byte(f), &head)
				switch head.Type {
				case "content", "reasoning":
					if head.Content == "" && head.Reasoning == "" {
						continue
					}
				}
				wantTypes = append(wantTypes, head.Type)
			}
			var gotTypes []string
			var steps []plexon.WebStep
			var lastWeb *plexon.WebUsage
			sources := 0
			for ev, err := range s.All() {
				if err != nil {
					t.Fatal(err)
				}
				gotTypes = append(gotTypes, string(ev.Type))
				switch ev.Type {
				case plexon.ChatWebTool:
					steps = append(steps, *ev.WebTool)
				case plexon.ChatSources:
					sources += len(ev.Sources)
				case plexon.ChatCitation:
					if ev.Citation == nil || ev.Citation.URL == "" {
						t.Errorf("citation event = %+v", ev)
					}
				case plexon.ChatUsage:
					if ev.Web == nil {
						t.Errorf("a usage event of a web turn carries no web: %+v", ev)
					}
					lastWeb = ev.Web
				}
			}
			if strings.Join(gotTypes, ",") != strings.Join(wantTypes, ",") {
				t.Errorf("events:\n got %v\nwant %v", gotTypes, wantTypes)
			}
			if len(steps) != want.steps {
				t.Errorf("%d web steps, want %d: %+v", len(steps), want.steps, steps)
			}
			for _, st := range steps {
				switch st.Action {
				case plexon.WebActionSearch:
					if st.Tool != plexon.WebToolSearch || st.Query == "" {
						t.Errorf("search step = %+v", st)
					}
				case plexon.WebActionFindInPage:
					if st.Tool != plexon.WebToolSearch || st.Query == "" || st.URL == "" {
						t.Errorf("find step = %+v", st)
					}
				case plexon.WebActionOpenPage:
					if st.Tool != plexon.WebToolSearch || st.URL == "" {
						t.Errorf("open step = %+v", st)
					}
				case plexon.WebActionReadLink:
					if st.Tool != plexon.WebToolReadURL || st.URL == "" {
						t.Errorf("read step = %+v", st)
					}
				default:
					t.Errorf("step = %+v", st)
				}
			}
			if sources != want.sources {
				t.Errorf("%d sources in the events, want %d", sources, want.sources)
			}
			resp := s.Response()
			checkWebAnswer(t, resp, want)
			if lastWeb == nil || *lastWeb != *resp.Web {
				t.Errorf("the gathered web %+v is not the last usage event's %+v", resp.Web, lastWeb)
			}
			if resp.Response == "" {
				t.Error("no reply")
			}
		})
	}
}

// A collected stream answers what Chat answers for the same turn.
func TestChatStreamWholeWebAnswerQueuesItsEvents(t *testing.T) {
	c, fs := newClient(t, companyKey)
	fs.On("POST /api/v1/chat", fakeserver.JSON(200, fixture(t, "webtools_client_search_plain.json")[0]))
	s := chatOnce(t, c)
	counts := map[plexon.ChatEventType]int{}
	var usage plexon.ChatEvent
	for ev, err := range s.All() {
		if err != nil {
			t.Fatal(err)
		}
		counts[ev.Type]++
		if ev.Type == plexon.ChatUsage {
			usage = ev
		}
	}
	if counts[plexon.ChatSources] != 1 || counts[plexon.ChatCitation] != 5 || counts[plexon.ChatContent] != 1 {
		t.Errorf("events = %v", counts)
	}
	if usage.Web == nil || usage.Web.Searches != 1 {
		t.Errorf("usage event = %+v", usage)
	}
	got := s.Response()
	checkWebAnswer(t, got, webWant{sources: 4, citations: 5, searches: 1, searchRequests: 1})

	plain, err := c.Account("a").Chat(context.Background(), plexon.ChatRequest{Messages: []plexon.Message{plexon.UserText("x")}})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got.Sources, plain.Sources) || !reflect.DeepEqual(got.Citations, plain.Citations) || !reflect.DeepEqual(got.Web, plain.Web) {
		t.Errorf("the collected stream and Chat differ:\n stream %+v %+v %+v\n   chat %+v %+v %+v", got.Sources, got.Citations, got.Web, plain.Sources, plain.Citations, plain.Web)
	}
	if got.Usage == nil || plain.Usage == nil || got.Usage.WebSearchRequests != plain.Usage.WebSearchRequests || got.Usage.WebFetchRequests != plain.Usage.WebFetchRequests {
		t.Errorf("usage: stream %+v, chat %+v", got.Usage, plain.Usage)
	}
}

// A source of a read page can carry its link alone, as production sends it.
func TestChatDecodesALinkOnlySource(t *testing.T) {
	c, fs := newClient(t, companyKey)
	fs.On("POST /api/v1/chat", fakeserver.JSON(200, `{"success":true,"response":"go1.27","sources":[{"url":"https://go.dev/VERSION?m=text"}],"web":{"searches":0,"pages":1,"served":true}}`))
	resp, err := c.Account("a").Chat(context.Background(), plexon.ChatRequest{Messages: []plexon.Message{plexon.UserText("x")}, WebTools: &plexon.WebTools{ReadURLs: true}})
	if err != nil {
		t.Fatal(err)
	}
	if want := []plexon.Source{{URL: "https://go.dev/VERSION?m=text"}}; !reflect.DeepEqual(resp.Sources, want) {
		t.Errorf("sources = %+v, want %+v", resp.Sources, want)
	}
}

// What Response answers is the caller's own: editing it mid-stream leaves
// the gathered answer as it was.
func TestChatStreamResponseIsACopy(t *testing.T) {
	c, fs := newClient(t, companyKey)
	fs.On("POST /api/v1/chat", fakeserver.Stream(
		`data:{"type":"sources","sources":[{"title":"A","url":"https://example.com/"}]}`,
		`data:{"type":"content","content":"Hello."}`,
		`data:{"type":"citation","citation":{"url":"https://example.com/","cited_text":"Hello."}}`,
		`data:{"type":"sources","sources":[{"title":"B","url":"https://example.org/"}]}`,
		`data:[DONE]`))
	s := chatOnce(t, c)
	for range 3 {
		if !s.Next() {
			t.Fatal(s.Err())
		}
	}
	mid := s.Response()
	mid.Sources[0].Title = "changed"
	mid.Citations[0].CitedText = "changed"
	resp, err := s.Collect()
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.Sources) != 2 || resp.Sources[0].Title != "A" || resp.Citations[0].CitedText != "Hello." {
		t.Errorf("an edit of a mid-stream response reached the stream: %+v %+v", resp.Sources, resp.Citations)
	}
}

// A tool call read in the middle of a stream is the caller's own: editing
// its arguments leaves the call the stream is still gathering as it was.
func TestChatStreamResponseToolCallsAreACopy(t *testing.T) {
	c, fs := newClient(t, companyKey)
	fs.On("POST /api/v1/chat", fakeserver.Stream(
		`data:{"type":"tool_call","tool_id":"call_a","name":"get_weather","args":"{\"city\":"}`,
		`data:{"type":"tool_call","tool_id":"call_a","name":"get_weather","args":"\"Athens\"}"}`,
		`data:[DONE]`))
	s := chatOnce(t, c)
	if !s.Next() {
		t.Fatal(s.Err())
	}
	mid := s.Response()
	mid.ToolCalls[0].Function.Arguments = "changed"
	resp, err := s.Collect()
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.ToolCalls) != 1 || resp.ToolCalls[0].Function.Arguments != `{"city":"Athens"}` {
		t.Errorf("an edit of a mid-stream response reached the gathered call: %+v", resp.ToolCalls)
	}
}

// The web counts of a usage event and of a response are the caller's own.
func TestChatStreamWebCountsAreCopies(t *testing.T) {
	c, fs := newClient(t, companyKey)
	fs.On("POST /api/v1/chat", fakeserver.Stream(
		`data:{"type":"usage","usage":{"prompt_tokens":10,"completion_tokens":2,"total_tokens":12},"web":{"searches":1,"pages":2,"served":true}}`,
		`data:{"type":"content","content":"Hello."}`,
		`data:[DONE]`))
	s := chatOnce(t, c)
	if !s.Next() {
		t.Fatal(s.Err())
	}
	if ev := s.Event(); ev.Web != nil {
		ev.Web.Searches = 99
	}
	if mid := s.Response(); mid.Web != nil {
		mid.Web.Pages = 99
	}
	resp, err := s.Collect()
	if err != nil {
		t.Fatal(err)
	}
	if resp.Web == nil || resp.Web.Searches != 1 || resp.Web.Pages != 2 {
		t.Errorf("an edit of an event or a response reached the gathered web counts: %+v", resp.Web)
	}
}

// On a whole answer the queued events are the caller's own too.
func TestChatStreamWholeAnswerEventsAreCopies(t *testing.T) {
	c, fs := newClient(t, companyKey)
	fs.On("POST /api/v1/chat", fakeserver.JSON(200, `{"success":true,"response":"Hello.","sources":[{"title":"A","url":"https://example.com/"}],"citations":[{"url":"https://example.com/","cited_text":"Hello."}],"usage":{"prompt_tokens":10,"completion_tokens":2,"total_tokens":12},"web":{"searches":1,"pages":0,"served":true}}`))
	s := chatOnce(t, c)
	for ev, err := range s.All() {
		if err != nil {
			t.Fatal(err)
		}
		switch ev.Type {
		case plexon.ChatSources:
			ev.Sources[0].Title = "changed"
		case plexon.ChatCitation:
			ev.Citation.CitedText = "changed"
		case plexon.ChatUsage:
			ev.Web.Searches = 99
		}
	}
	resp := s.Response()
	if resp.Sources[0].Title != "A" || resp.Citations[0].CitedText != "Hello." || resp.Web.Searches != 1 {
		t.Errorf("an edit of an event reached the gathered answer: %+v %+v %+v", resp.Sources, resp.Citations, resp.Web)
	}
}

func TestChatStreamWebNotServed(t *testing.T) {
	c, fs := newClient(t, companyKey)
	fs.On("POST /api/v1/chat", fakeserver.Stream(
		`data:{"type":"content","content":"From what I know, Go 1.27."}`,
		`data:{"type":"usage","usage":{"prompt_tokens":10,"completion_tokens":2,"total_tokens":12},"web":{"searches":0,"pages":0,"served":false}}`,
		`data:[DONE]`))
	resp, err := chatOnce(t, c).Collect()
	if err != nil {
		t.Fatal(err)
	}
	if resp.Web == nil || resp.Web.Served || resp.Web.Searches != 0 || resp.Web.Pages != 0 {
		t.Errorf("web = %+v, want asked and not served", resp.Web)
	}
}

func TestChatWithoutWebToolsHasNoWeb(t *testing.T) {
	c, fs := newClient(t, companyKey)
	fs.On("POST /api/v1/chat", fakeserver.Stream(bakeryStream...))
	resp, err := chatOnce(t, c).Collect()
	if err != nil {
		t.Fatal(err)
	}
	if resp.Web != nil || resp.Sources != nil || resp.Citations != nil {
		t.Errorf("a turn without web tools: web %+v, sources %v, citations %v", resp.Web, resp.Sources, resp.Citations)
	}
}

func TestChatStreamDeliversAnUnknownWebAction(t *testing.T) {
	c, fs := newClient(t, companyKey)
	fs.On("POST /api/v1/chat", fakeserver.Stream(
		`data:{"type":"web_tool","web_tool":{"tool":"web_map","action":"scroll_page","url":"https://example.com/"}}`,
		`data:{"type":"sources","sources":[{"title":"A","url":"https://example.com/"},{"title":"B","url":"https://example.org/"}]}`,
		`data:{"type":"sources","sources":[{"title":"A again","url":"https://example.com/"}]}`,
		`data:[DONE]`))
	s := chatOnce(t, c)
	var steps []plexon.WebStep
	for ev, err := range s.All() {
		if err != nil {
			t.Fatal(err)
		}
		if ev.Type == plexon.ChatWebTool {
			steps = append(steps, *ev.WebTool)
		}
	}
	if len(steps) != 1 || steps[0].Action != "scroll_page" || steps[0].Tool != "web_map" || steps[0].URL != "https://example.com/" {
		t.Errorf("steps = %+v", steps)
	}
	if got := s.Response().Sources; len(got) != 2 || got[0].Title != "A" || got[1].URL != "https://example.org/" {
		t.Errorf("sources = %+v, want each address once, first seen first", got)
	}
}
