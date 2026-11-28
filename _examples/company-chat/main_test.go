package main

import (
	"bufio"
	"encoding/json"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/hellenic-development/plexon-go"
	"github.com/hellenic-development/plexon-go/internal/fakeserver"
)

const testKey = "plx_c_0123456789012345678901234567890123456789abc"

// visitor is a browser: one cookie jar against the company server.
type visitor struct {
	t    *testing.T
	base string
	hc   *http.Client
}

func newVisitor(t *testing.T, base string) *visitor {
	jar, _ := cookiejar.New(nil)
	return &visitor{t: t, base: base, hc: &http.Client{Jar: jar}}
}

// say sends a message and answers the events the page would read.
func (v *visitor) say(text string) []event {
	v.t.Helper()
	body, _ := json.Marshal(map[string]string{"message": text})
	res, err := v.hc.Post(v.base+"/api/chat", "application/json", strings.NewReader(string(body)))
	if err != nil {
		v.t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		v.t.Fatalf("chat answered %s", res.Status)
	}
	var evs []event
	sc := bufio.NewScanner(res.Body)
	for sc.Scan() {
		if data, ok := strings.CutPrefix(sc.Text(), "data: "); ok {
			var ev event
			if err := json.Unmarshal([]byte(data), &ev); err != nil {
				v.t.Fatal(err)
			}
			evs = append(evs, ev)
		}
	}
	return evs
}

func (v *visitor) history() []line {
	v.t.Helper()
	res, err := v.hc.Get(v.base + "/api/history")
	if err != nil {
		v.t.Fatal(err)
	}
	defer res.Body.Close()
	var out struct {
		Messages []line `json:"messages"`
	}
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
		v.t.Fatal(err)
	}
	return out.Messages
}

func setup(t *testing.T) (*fakeserver.Server, string) {
	fs := fakeserver.New(t)
	// Every turn first asks which tools Plexon runs (once per client).
	fs.On("POST /api/v1/mcp", fakeserver.JSON(200, toolList))
	shop := httptest.NewServer(newServer(plexon.New(testKey, plexon.WithBaseURL(fs.URL))))
	t.Cleanup(shop.Close)
	return fs, shop.URL
}

func TestTwoTurnsSendTheWholeHistoryUnderOneHandle(t *testing.T) {
	fs, shop := setup(t)
	fs.On("POST /api/v1/chat",
		fakeserver.Stream(`data:{"type":"content","content":"We open "}`, `data:{"type":"content","content":"at 7:00."}`,
			`data:{"type":"usage","usage":{"prompt_tokens":3476,"completion_tokens":20,"total_tokens":3496}}`,
			`data:{"type":"metered","metered":{"cost":0,"cost_microcredits":181760,"rate_card":"peak","purchased":0,"pool":19515}}`, `data:[DONE]`),
		fakeserver.Stream(`data:{"type":"content","content":"Closed on Sunday."}`, `data:[DONE]`))
	v := newVisitor(t, shop)

	evs := v.say("When are you open?")
	if len(evs) != 3 || evs[0].Text != "We open " || evs[1].Text != "at 7:00." || evs[2].Type != "done" || evs[2].Tokens != 3496 || evs[2].Cost != 0.18176 {
		t.Fatalf("events = %+v", evs)
	}
	v.say("And on Sunday?")

	reqs := chatRequests(fs)
	first, second := reqs[0], reqs[1]
	handle := first.Header.Get("X-Plexon-Handle")
	if !strings.HasPrefix(handle, "web-") || second.Header.Get("X-Plexon-Handle") != handle {
		t.Errorf("handles %q and %q", handle, second.Header.Get("X-Plexon-Handle"))
	}
	if first.Header.Get("Authorization") != "Bearer "+testKey {
		t.Error("the key was not sent upstream")
	}
	body := second.JSON(t)
	msgs := body["messages"].([]any)
	if len(msgs) != 3 || msgs[1].(map[string]any)["content"] != "We open at 7:00." || msgs[2].(map[string]any)["content"] != "And on Sunday?" {
		t.Errorf("the second call did not carry the history: %v", msgs)
	}
	if !strings.Contains(body["persona_system_prompt"].(string), "Crumb & Kettle") || body["flags"].(map[string]any)["disable_system_prompts"] != true {
		t.Errorf("the shop's role was not sent: %v", body)
	}
	if h := v.history(); len(h) != 4 || h[3].Text != "Closed on Sunday." || h[3].Role != "assistant" {
		t.Errorf("history = %+v", h)
	}

	// Another browser is another customer with an empty history.
	other := newVisitor(t, shop)
	if h := other.history(); len(h) != 0 {
		t.Errorf("a second visitor saw %d messages", len(h))
	}
}

func TestAFailedTurnLeavesNoTraceAndHidesPlexonsWords(t *testing.T) {
	fs, shop := setup(t)
	fs.On("POST /api/v1/chat",
		fakeserver.Error(402, "credits_exhausted", "Your credits and the company pool cannot pay for this call."),
		fakeserver.Stream(`data:{"type":"content","content":"Half an ans"}`, `data:{"type":"error","error":"upstream reset","kind":"server_restarting","status":503,"is_done":true}`),
		fakeserver.Stream(`data:{"type":"content","content":"Hello."}`, `data:[DONE]`))
	v := newVisitor(t, shop)

	evs := v.say("Hi")
	if len(evs) != 1 || evs[0].Type != "error" || strings.Contains(evs[0].Text, "credits") || !strings.Contains(evs[0].Text, "not available") {
		t.Fatalf("events = %+v", evs)
	}
	if h := v.history(); len(h) != 0 {
		t.Fatalf("a failed turn stayed in the history: %+v", h)
	}

	evs = v.say("Hi again")
	last := evs[len(evs)-1]
	if last.Type != "error" || !strings.Contains(last.Text, "busy") || strings.Contains(last.Text, "upstream") {
		t.Fatalf("events = %+v", evs)
	}
	if h := v.history(); len(h) != 0 {
		t.Fatalf("a turn that failed part of the way stayed: %+v", h)
	}

	v.say("Third time")
	if msgs := fs.Last().JSON(t)["messages"].([]any); len(msgs) != 1 {
		t.Errorf("the failed turns were sent again: %v", msgs)
	}
}

func TestBadMessagesAndTheKeyNeverReachThePage(t *testing.T) {
	fs, shop := setup(t)
	v := newVisitor(t, shop)
	for _, body := range []string{`{"message":"   "}`, `not json`, `{"message":"` + strings.Repeat("a", maxMessageLen+1) + `"}`} {
		res, err := v.hc.Post(shop+"/api/chat", "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != http.StatusBadRequest {
			t.Errorf("%.20s answered %s", body, res.Status)
		}
	}
	if n := len(fs.Requests()); n != 0 {
		t.Errorf("%d calls went upstream", n)
	}
	for _, path := range []string{"/", "/app.js", "/style.css"} {
		res, err := v.hc.Get(shop + path)
		if err != nil {
			t.Fatal(err)
		}
		var sb strings.Builder
		sc := bufio.NewScanner(res.Body)
		sc.Buffer(nil, 1<<20)
		for sc.Scan() {
			sb.WriteString(sc.Text())
		}
		res.Body.Close()
		if res.StatusCode != 200 || strings.Contains(sb.String(), "plx_c_") {
			t.Errorf("%s: status %d, or it carries a key", path, res.StatusCode)
		}
	}
}

const toolList = `{"jsonrpc":"2.0","id":1,"result":{"ttlMs":3600000,"cacheScope":"public","tools":[{"name":"plexon_nutrition","description":"Looks up foods.","inputSchema":{"type":"object"}}]}}`

func chatRequests(fs *fakeserver.Server) []fakeserver.Request {
	var out []fakeserver.Request
	for _, r := range fs.Requests() {
		if r.Path == "/api/v1/chat" {
			out = append(out, r)
		}
	}
	return out
}

func TestANutritionQuestionRunsTheHostedToolBetweenTwoCalls(t *testing.T) {
	fs, shop := setup(t)
	fs.On("POST /api/v1/mcp",
		fakeserver.JSON(200, `{"jsonrpc":"2.0","id":2,"result":{"content":[{"type":"text","text":"cinnamon bun, 100 g: 370 kcal"}],"structuredContent":{}}}`))
	fs.On("POST /api/v1/chat",
		fakeserver.Stream(
			`data:{"type":"content","content":"Let me check."}`,
			`data:{"type":"tool_call","tool_id":"call_1","name":"plexon_nutrition","args":"{\"items\":[{\"name\":\"cinnamon bun\","}`,
			`data:{"type":"tool_call","tool_id":"call_1","name":"plexon_nutrition","args":"\"grams\":100}]}"}`,
			`data:{"type":"usage","usage":{"total_tokens":3500}}`,
			`data:{"type":"metered","metered":{"cost":0,"cost_microcredits":100000,"rate_card":"peak","purchased":0}}`, `data:[DONE]`),
		fakeserver.Stream(
			`data:{"type":"content","content":"About 370 kcal for a typical bun."}`,
			`data:{"type":"usage","usage":{"total_tokens":3700}}`,
			`data:{"type":"metered","metered":{"cost":0,"cost_microcredits":50000,"rate_card":"peak","purchased":0}}`, `data:[DONE]`))
	v := newVisitor(t, shop)

	evs := v.say("How many calories in a cinnamon bun?")
	var kinds []string
	var text strings.Builder
	for _, ev := range evs {
		kinds = append(kinds, ev.Type)
		text.WriteString(ev.Text)
	}
	if got := strings.Join(kinds, " "); got != "delta tool delta delta done" {
		t.Fatalf("events = %s", got)
	}
	if text.String() != "Let me check.\n\nAbout 370 kcal for a typical bun." {
		t.Errorf("text = %q", text.String())
	}
	if done := evs[len(evs)-1]; done.Tokens != 7200 || done.Cost != 0.15 {
		t.Errorf("the turn's cost must add up both calls: %+v", done)
	}

	var chats, calls []fakeserver.Request
	for _, r := range fs.Requests() {
		switch {
		case r.Path == "/api/v1/chat":
			chats = append(chats, r)
		case r.Header.Get("Mcp-Method") == "tools/call":
			calls = append(calls, r)
		}
	}
	if len(chats) != 2 || len(calls) != 1 {
		t.Fatalf("%d chat calls and %d tool calls", len(chats), len(calls))
	}
	if tools := chats[0].JSON(t)["mcp_tools"].([]any); len(tools) != 1 || tools[0].(map[string]any)["name"] != "plexon_nutrition" {
		t.Errorf("the hosted tool was not offered: %v", tools)
	}
	args := calls[0].JSON(t)["params"].(map[string]any)["arguments"].(map[string]any)
	if items := args["items"].([]any); items[0].(map[string]any)["name"] != "cinnamon bun" {
		t.Errorf("tool arguments = %v", args)
	}
	msgs := chats[1].JSON(t)["messages"].([]any)
	if len(msgs) != 3 {
		t.Fatalf("the second call carried %d messages", len(msgs))
	}
	asst, tool := msgs[1].(map[string]any), msgs[2].(map[string]any)
	if asst["role"] != "assistant" || len(asst["tool_calls"].([]any)) != 1 || tool["role"] != "tool" || tool["tool_call_id"] != "call_1" || tool["content"] != "cinnamon bun, 100 g: 370 kcal" {
		t.Errorf("messages = %v", msgs)
	}

	// The page's transcript shows words only, never the tool traffic.
	h := v.history()
	if len(h) != 3 || h[1].Text != "Let me check." || h[2].Text != "About 370 kcal for a typical bun." {
		t.Errorf("history = %+v", h)
	}
}

func TestAToolThatFailsStillGetsAnAnswerAndTheLoopEnds(t *testing.T) {
	fs, shop := setup(t)
	fs.On("POST /api/v1/mcp", fakeserver.Error(429, "rate_limited", "Too many calls.", "Retry-After: 1"))
	// A model that never stops asking for the tool.
	fs.On("POST /api/v1/chat", fakeserver.Stream(`data:{"type":"tool_call","tool_id":"call_1","name":"plexon_nutrition","args":"{}"}`, `data:[DONE]`))
	v := newVisitor(t, shop)

	evs := v.say("Calories?")
	if last := evs[len(evs)-1]; last.Type != "error" {
		t.Fatalf("events = %+v", evs)
	}
	var chats []fakeserver.Request
	for _, r := range fs.Requests() {
		if r.Path == "/api/v1/chat" {
			chats = append(chats, r)
		}
	}
	if len(chats) != maxToolRounds+1 {
		t.Fatalf("%d chat calls, want %d", len(chats), maxToolRounds+1)
	}
	if _, offered := chats[maxToolRounds].JSON(t)["mcp_tools"]; offered {
		t.Error("the last round still offered tools")
	}
	second := chats[1].JSON(t)["messages"].([]any)
	if tool := second[2].(map[string]any); tool["role"] != "tool" || !strings.Contains(tool["content"].(string), "not available") {
		t.Errorf("a failed tool call was left unanswered: %v", second)
	}
	if h := v.history(); len(h) != 0 {
		t.Errorf("a turn that never answered stayed in the history: %+v", h)
	}
}
