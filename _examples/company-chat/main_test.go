package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"maps"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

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
	return v.sayWith(map[string]string{"message": text})
}

// sayWith sends a whole chat body and answers the events the page would read.
func (v *visitor) sayWith(in any) []event {
	v.t.Helper()
	body, _ := json.Marshal(in)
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

func setup(t *testing.T) (*fakeserver.Server, string) { return setupWeb(t, false) }

// setupWeb is setup with the -web flag set as given. Plexon lists the food
// lookup alone.
func setupWeb(t *testing.T, web bool) (*fakeserver.Server, string) {
	fs := fakeserver.New(t)
	// Every turn first asks which tools Plexon runs (once per client).
	fs.On("POST /api/v1/mcp", fakeserver.JSON(200, toolList))
	return fs, startShop(t, fs, web)
}

// startShop starts the company server in front of the fake. When the test
// ends it checks every chat call the server made: none may carry both web
// tools and tools, since Plexon refuses that call.
func startShop(t *testing.T, fs *fakeserver.Server, web bool) string {
	t.Helper()
	return startShopWith(t, fs, web, nil)
}

// startShopWith is startShop with the store -knowledge named, nil for none.
func startShopWith(t *testing.T, fs *fakeserver.Server, web bool, store *knowledgeStore) string {
	t.Helper()
	shop := httptest.NewServer(newServer(plexon.New(testKey, plexon.WithBaseURL(fs.URL)), web, store))
	t.Cleanup(shop.Close)
	t.Cleanup(func() {
		for i, r := range chatRequests(fs) {
			var body map[string]json.RawMessage
			if err := json.Unmarshal(r.Body, &body); err != nil {
				t.Errorf("chat call %d: %v", i+1, err)
				continue
			}
			_, web := body["web_tools"]
			_, tools := body["mcp_tools"]
			if web && tools {
				t.Errorf("chat call %d sent web tools and tools together", i+1)
			}
		}
	})
	return shop.URL
}

// golden answers a file of the repository's testdata: what Plexon's tool
// route answers, as recorded.
func golden(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

const (
	nutritionAnswer = `{"jsonrpc":"2.0","id":2,"result":{"content":[{"type":"text","text":"cinnamon bun, 100 g: 370 kcal"}],"structuredContent":{}}}`
	searchTool      = "plexon_web_search"
	readTool        = "plexon_read_url"
)

// hostedRoute answers Plexon's tool route as the real one does: the three
// tools it lists today, and each tool call by the name it carries. A name in
// calls replaces that tool's recorded answer.
func hostedRoute(t *testing.T, calls map[string]http.HandlerFunc) http.HandlerFunc {
	t.Helper()
	list := fakeserver.JSON(200, golden(t, "hosted_web_tools_list.json"))
	answers := map[string]http.HandlerFunc{
		"plexon_nutrition": fakeserver.JSON(200, nutritionAnswer),
		searchTool:         fakeserver.JSON(200, golden(t, "hosted_web_search_result.json")),
		readTool:           fakeserver.JSON(200, golden(t, "hosted_read_url_result.json")),
	}
	maps.Copy(answers, calls)
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Mcp-Method") == "tools/list" {
			list(w, r)
			return
		}
		h, ok := answers[r.Header.Get("Mcp-Name")]
		if !ok {
			t.Errorf("a call to an unknown tool %q", r.Header.Get("Mcp-Name"))
			http.Error(w, "no such tool", http.StatusNotFound)
			return
		}
		h(w, r)
	}
}

// setupTools is setupWeb against a Plexon that lists all three of its tools.
func setupTools(t *testing.T, web bool, calls map[string]http.HandlerFunc) (*fakeserver.Server, string) {
	fs := fakeserver.New(t)
	fs.On("POST /api/v1/mcp", hostedRoute(t, calls))
	return fs, startShop(t, fs, web)
}

// toolNames answers the names of the tools a chat call offered.
func toolNames(t *testing.T, r fakeserver.Request) []string {
	t.Helper()
	var names []string
	tools, _ := r.JSON(t)["mcp_tools"].([]any)
	for _, tool := range tools {
		names = append(names, tool.(map[string]any)["name"].(string))
	}
	return names
}

// toolCalls answers the tool calls the server forwarded to Plexon.
func toolCalls(fs *fakeserver.Server) []fakeserver.Request {
	var out []fakeserver.Request
	for _, r := range fs.Requests() {
		if r.Path == "/api/v1/mcp" && r.Header.Get("Mcp-Method") == "tools/call" {
			out = append(out, r)
		}
	}
	return out
}

// toolText answers the text a recorded tool answer gives back to the model.
func toolText(t *testing.T, name string) string {
	t.Helper()
	var out struct {
		Result struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(golden(t, name)), &out); err != nil {
		t.Fatal(err)
	}
	return out.Result.Content[0].Text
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
	for _, path := range []string{"/", "/app.js", "/style.css", "/vendor/marked.umd.js", "/vendor/purify.min.js"} {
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

	// The page's transcript shows words only, never the tool traffic, and
	// the turn as one reply, the way the live page showed it.
	h := v.history()
	if len(h) != 2 || h[1].Text != text.String() {
		t.Errorf("history = %+v", h)
	}
}

func TestAToolThatFailsStillGetsAnAnswerAndTheLoopEnds(t *testing.T) {
	refused := fakeserver.Error(429, "rate_limited", "Too many calls.", "Retry-After: 1")
	for name, tc := range map[string]struct {
		web  bool
		role string
	}{
		"without -web": {false, todaysRole},
		"with -web":    {true, allToolsRole},
	} {
		t.Run(name, func(t *testing.T) {
			fs, shop := setupTools(t, tc.web, map[string]http.HandlerFunc{"plexon_nutrition": refused})
			// A model that never stops asking for the tool.
			fs.On("POST /api/v1/chat", fakeserver.Stream(`data:{"type":"tool_call","tool_id":"call_1","name":"plexon_nutrition","args":"{}"}`, `data:[DONE]`))
			v := newVisitor(t, shop)

			evs := v.say("Calories?")
			if last := evs[len(evs)-1]; last.Type != "error" {
				t.Fatalf("events = %+v", evs)
			}
			chats := chatRequests(fs)
			if len(chats) != maxToolRounds+1 {
				t.Fatalf("%d chat calls, want %d", len(chats), maxToolRounds+1)
			}
			// The last round sends what round one sent, the role and the
			// tools, which keeps part of its opening in the prompt cache,
			// and forbids a call with tool_choice none.
			first, last := chats[0].JSON(t), chats[maxToolRounds].JSON(t)
			if last["tool_choice"] != plexon.ToolChoiceNone {
				t.Errorf("the last round's tool_choice = %v, want none", last["tool_choice"])
			}
			if last["mcp_tools"] == nil || fmt.Sprint(last["mcp_tools"]) != fmt.Sprint(first["mcp_tools"]) {
				t.Errorf("the last round's tools:\n%v\nwant round one's:\n%v", last["mcp_tools"], first["mcp_tools"])
			}
			for i, c := range chats {
				if role := roleOf(t, c); role != tc.role {
					t.Errorf("round %d sent another role:\n%s", i, role)
				}
				if _, set := c.JSON(t)["tool_choice"]; set && i < maxToolRounds {
					t.Errorf("round %d set tool_choice", i)
				}
			}
			second := chats[1].JSON(t)["messages"].([]any)
			if tool := second[2].(map[string]any); tool["role"] != "tool" || !strings.Contains(tool["content"].(string), "not available") {
				t.Errorf("a failed tool call was left unanswered: %v", second)
			}
			if h := v.history(); len(h) != 0 {
				t.Errorf("a turn that never answered stayed in the history: %+v", h)
			}
		})
	}
}

// lastWord is the sentence that closes the tool loop, as the model reads it.
const lastWord = "No more lookups on this turn: answer from what you already have."

// The sentence that closes the loop rides the last tool result of the round
// before the last, as its final line: no message is added, no user message
// carries it, and no earlier round sends it. The history keeps it, so the
// next turn sends the same bytes the last round sent.
func TestTheLastWordRidesTheLastToolResult(t *testing.T) {
	fs, shop := setupTools(t, false, nil)
	ask := func(ids ...string) http.HandlerFunc {
		frames := []string{}
		for _, id := range ids {
			frames = append(frames, toolCallFrame(id, "plexon_nutrition", `{}`))
		}
		return fakeserver.Stream(append(frames, `data:[DONE]`)...)
	}
	fs.On("POST /api/v1/chat", ask("call_1"), ask("call_2"), ask("call_3", "call_4"),
		fakeserver.Stream(`data:{"type":"content","content":"About 370 kcal."}`, `data:[DONE]`))
	v := newVisitor(t, shop)
	if evs := v.say("Calories?"); evs[len(evs)-1].Type != "done" {
		t.Fatalf("events:\n%s", trace(evs))
	}
	chats := chatRequests(fs)
	if len(chats) != maxToolRounds+1 {
		t.Fatalf("%d chat calls, want %d", len(chats), maxToolRounds+1)
	}
	for i, c := range chats[:maxToolRounds] {
		if strings.Contains(string(c.Body), "No more lookups") {
			t.Errorf("round %d already carried the last word", i)
		}
	}
	msgs := chats[maxToolRounds].JSON(t)["messages"].([]any)
	if len(msgs) != 1+3*2+1 {
		t.Fatalf("the last round carried %d messages, want a question, two tool cycles of one call and one of two", len(msgs))
	}
	for _, m := range msgs {
		if m := m.(map[string]any); m["role"] == "user" && strings.Contains(fmt.Sprint(m["content"]), "No more lookups") {
			t.Errorf("a user message carried the last word: %v", m)
		}
	}
	prev, final := msgs[len(msgs)-2].(map[string]any), msgs[len(msgs)-1].(map[string]any)
	if final["role"] != "tool" || final["tool_call_id"] != "call_4" {
		t.Fatalf("the last message is %v", final)
	}
	if want := prev["content"].(string) + "\n" + lastWord; final["content"] != want {
		t.Errorf("the last tool result:\n%q\nwant:\n%q", final["content"], want)
	}

	v.say("Thanks")
	next := chatRequests(fs)[maxToolRounds+1].JSON(t)["messages"].([]any)
	if len(next) < len(msgs) || fmt.Sprint(next[:len(msgs)]) != fmt.Sprint(msgs) {
		t.Errorf("the next turn does not open with what the last round sent:\n%v\nwant:\n%v", next, msgs)
	}
}

// A model may call a tool in the last round anyway. None of the calls runs.
// With words beside them the words are the answer, kept as a plain assistant
// message the next turn can send; with none the turn fails and leaves no
// trace.
func TestALastRoundThatCallsAToolAnyway(t *testing.T) {
	ask := fakeserver.Stream(toolCallFrame("call_1", "plexon_nutrition", `{}`), `data:[DONE]`)

	t.Run("with words", func(t *testing.T) {
		fs, shop := setupTools(t, false, nil)
		fs.On("POST /api/v1/chat", ask, ask, ask,
			fakeserver.Stream(`data:{"type":"content","content":"About 370 kcal."}`, toolCallFrame("call_9", "plexon_nutrition", `{}`), `data:[DONE]`),
			fakeserver.Stream(`data:{"type":"content","content":"You are welcome."}`, `data:[DONE]`))
		v := newVisitor(t, shop)
		evs := v.say("Calories?")
		if last := evs[len(evs)-1]; last.Type != "done" {
			t.Fatalf("events:\n%s", trace(evs))
		}
		if n := len(toolCalls(fs)); n != maxToolRounds {
			t.Errorf("%d tool calls ran, want %d: the last round's call must not run", n, maxToolRounds)
		}
		if h := v.history(); len(h) != 2 || h[1].Text != "About 370 kcal." {
			t.Errorf("history = %+v", h)
		}
		v.say("Thanks")
		next := chatRequests(fs)[maxToolRounds+1].JSON(t)["messages"].([]any)
		kept := next[len(next)-2].(map[string]any)
		if kept["role"] != "assistant" || kept["content"] != "About 370 kcal." || kept["tool_calls"] != nil {
			t.Errorf("the kept answer is %v, want a plain assistant message", kept)
		}
	})

	t.Run("without words", func(t *testing.T) {
		fs, shop := setupTools(t, false, nil)
		fs.On("POST /api/v1/chat", ask, ask, ask, ask,
			fakeserver.Stream(`data:{"type":"content","content":"Hello."}`, `data:[DONE]`))
		v := newVisitor(t, shop)
		if last := v.say("Calories?"); last[len(last)-1].Type != "error" {
			t.Fatalf("events:\n%s", trace(last))
		}
		if n := len(toolCalls(fs)); n != maxToolRounds {
			t.Errorf("%d tool calls ran, want %d", n, maxToolRounds)
		}
		if h := v.history(); len(h) != 0 {
			t.Errorf("history = %+v", h)
		}
		v.say("Hi")
		if msgs := fs.Last().JSON(t)["messages"].([]any); len(msgs) != 1 {
			t.Errorf("the failed turn left %d messages behind: %v", len(msgs)-1, msgs)
		}
	})
}

// Plexon's processing_failed, before the stream or as its error frame (which
// carries no kind), is worth a retry: the customer reads that, and never the
// shop's "call us" sentence for a turn the shop cannot fix.
func TestAnAnswerPlexonCouldNotGiveIsWorthARetry(t *testing.T) {
	const words = "Plexon could not answer this request. Try again in a few minutes."
	for name, h := range map[string]http.HandlerFunc{
		"before the stream":        fakeserver.Error(500, "processing_failed", words),
		"in the stream":            fakeserver.Stream(`data:{"type":"error","error":"` + words + `","status":500,"is_done":true}`),
		"in the stream, no status": fakeserver.Stream(`data:{"type":"error","error":"` + words + `","is_done":true}`),
		"in the stream, its kind":  fakeserver.Stream(`data:{"type":"error","error":"` + words + `","kind":"processing_failed","is_done":true}`),
	} {
		t.Run(name, func(t *testing.T) {
			fs, shop := setupTools(t, false, nil)
			fs.On("POST /api/v1/chat", h)
			evs := newVisitor(t, shop).say("Hi")
			if last := evs[len(evs)-1]; last.Type != "error" || last.Text != "The assistant could not answer that. Try again in a few minutes." {
				t.Errorf("events:\n%s", trace(evs))
			}
		})
	}
	// The other mappings stay: a refused key is the shop's to fix.
	if got := customerMessage(&plexon.Error{Status: 401, Key: plexon.KeyUnauthorized}); got != "The assistant is not available right now. Call the shop on 555 0142." {
		t.Errorf("a refused key reads %q", got)
	}
	if got := customerMessage(&plexon.Error{Status: 402, Key: plexon.KeyCreditsExhausted, InStream: true}); got != "The assistant is not available right now. Call the shop on 555 0142." {
		t.Errorf("spent credits in the stream read %q", got)
	}
}

// Every model busy on a stream ends with a 429 frame: kind processing_failed
// from a server that names it, no kind from one before that. Both read busy,
// as a 429 before the stream does.
func TestABusyModelOnAStreamReadsBusy(t *testing.T) {
	const words = "Plexon is busy right now. Try again in a few minutes."
	for name, h := range map[string]http.HandlerFunc{
		"before the stream":       fakeserver.Error(429, "rate_limited", "Too many calls.", "Retry-After: 1"),
		"in the stream, its kind": fakeserver.Stream(`data:{"type":"error","error":"` + words + `","kind":"processing_failed","status":429,"retry_after":20,"is_done":true}`),
		"in the stream, no kind":  fakeserver.Stream(`data:{"type":"error","error":"` + words + `","status":429,"retry_after":20,"is_done":true}`),
	} {
		t.Run(name, func(t *testing.T) {
			fs, shop := setupTools(t, false, nil)
			fs.On("POST /api/v1/chat", h)
			evs := newVisitor(t, shop).say("Hi")
			if last := evs[len(evs)-1]; last.Type != "error" || last.Text != "The assistant is busy. Try again in a moment." {
				t.Errorf("events:\n%s", trace(evs))
			}
		})
	}
}

// A turn whose calls all went through and that still has nothing to show (an
// empty reply, or a model that asked for tools after it was told to answer)
// is not a lost connection: the customer reads that it could not be answered.
func TestATurnWithNoAnswerIsNotALostConnection(t *testing.T) {
	ask := fakeserver.Stream(toolCallFrame("call_1", "plexon_nutrition", `{}`), `data:[DONE]`)
	for name, replies := range map[string][]http.HandlerFunc{
		"an empty reply":          {fakeserver.Stream(`data:[DONE]`)},
		"asking for tools to end": {ask, ask, ask, ask},
	} {
		t.Run(name, func(t *testing.T) {
			fs, shop := setupTools(t, false, nil)
			fs.On("POST /api/v1/chat", replies...)
			evs := newVisitor(t, shop).say("Calories?")
			if last := evs[len(evs)-1]; last.Type != "error" || last.Text != "The assistant could not answer that. Try again in a few minutes." {
				t.Errorf("events:\n%s", trace(evs))
			}
		})
	}
}

// A chat call Plexon refuses for the knowledge field (the store was deleted
// after the help desk started, or the field itself is wrong) is the shop's to
// fix, so the customer reads the shop's line.
func TestAKnowledgeFieldPlexonRefusesReadsTheShopsLine(t *testing.T) {
	for name, h := range map[string]http.HandlerFunc{
		"the store is gone": fakeserver.Error(404, "knowledge_store_not_found", "No knowledge store with that id."),
		"the field":         fakeserver.Error(400, "validation_error", "knowledge.stores: at most 16 stores."),
	} {
		t.Run(name, func(t *testing.T) {
			fs, shop := setupKnowledge(t, false, kayaks, nil)
			fs.On("POST /api/v1/chat", h)
			evs := newVisitor(t, shop).say("How much is a kayak?")
			if last := evs[len(evs)-1]; last.Type != "error" || last.Text != "The assistant is not available right now. Call the shop on 555 0142." {
				t.Errorf("events:\n%s", trace(evs))
			}
		})
	}
}

// A 1x1 PNG.
const tinyPNG = "data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNkYPhfDwAChwGA60e6kgAAAABJRU5ErkJggg=="

// post sends a chat body and answers the status, without reading events.
func (v *visitor) post(body any) int {
	v.t.Helper()
	b, _ := json.Marshal(body)
	res, err := v.hc.Post(v.base+"/api/chat", "application/json", strings.NewReader(string(b)))
	if err != nil {
		v.t.Fatal(err)
	}
	defer res.Body.Close()
	sc := bufio.NewScanner(res.Body)
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
	}
	return res.StatusCode
}

func firstUserContent(t *testing.T, r fakeserver.Request) []any {
	t.Helper()
	parts, ok := r.JSON(t)["messages"].([]any)[0].(map[string]any)["content"].([]any)
	if !ok {
		t.Fatalf("the message went as plain text: %s", r.Body)
	}
	return parts
}

func TestAnAttachedPictureReachesTheModelAsAPicture(t *testing.T) {
	fs, shop := setup(t)
	fs.On("POST /api/v1/chat", fakeserver.Stream(`data:{"type":"content","content":"A plate of beef and cabbage."}`, `data:[DONE]`))
	v := newVisitor(t, shop)

	if code := v.post(map[string]any{"message": "What are the macros of this?", "images": []string{tinyPNG}}); code != 200 {
		t.Fatalf("status %d", code)
	}
	parts := firstUserContent(t, chatRequests(fs)[0])
	if len(parts) != 2 {
		t.Fatalf("parts = %v", parts)
	}
	text, pic := parts[0].(map[string]any), parts[1].(map[string]any)
	if text["type"] != "text" || text["text"] != "What are the macros of this?" || pic["type"] != "image_url" || pic["image_url"].(map[string]any)["url"] != tinyPNG {
		t.Errorf("parts = %v", parts)
	}

	// A picture with no words is a message too.
	if code := v.post(map[string]any{"message": "  ", "images": []string{tinyPNG}}); code != 200 {
		t.Fatalf("a picture alone answered %d", code)
	}

	h := v.history()
	if len(h) != 4 || len(h[0].Images) != 1 || h[0].Images[0] != tinyPNG || h[0].Text != "What are the macros of this?" || len(h[2].Images) != 1 || h[2].Text != "" {
		t.Errorf("the transcript lost the pictures: %+v", h)
	}
}

func TestAPictureLinkInTheMessageIsSentAsAPicture(t *testing.T) {
	fs, shop := setup(t)
	fs.On("POST /api/v1/chat", fakeserver.Stream(`data:{"type":"content","content":"Beef and cabbage."}`, `data:[DONE]`))
	v := newVisitor(t, shop)

	link := "https://example.com/wp-content/uploads/2026/02/Beef-Cabbage-Skillet-04.JPG?w=800"
	var fetched []string
	stubFetch(t, func(_ context.Context, l string) (string, error) {
		fetched = append(fetched, l)
		return tinyPNG, nil
	})
	evs := v.say("Give me the macros of " + link + " please, and see https://example.com/page too")
	if evs[0].Type != "picture" || evs[0].Text != tinyPNG {
		t.Errorf("the page was not shown the picture: %+v", evs[0])
	}
	if len(fetched) != 1 || fetched[0] != link {
		t.Fatalf("only the picture link is downloaded: %v", fetched)
	}
	parts := firstUserContent(t, chatRequests(fs)[0])
	if len(parts) != 2 {
		t.Fatalf("parts = %v", parts)
	}
	// The model gets the picture itself, never the link to fetch.
	if pic := parts[1].(map[string]any); pic["type"] != "image_url" || pic["image_url"].(map[string]any)["url"] != tinyPNG {
		t.Errorf("parts = %v", parts)
	}
	if text := parts[0].(map[string]any)["text"].(string); !strings.Contains(text, link) {
		t.Errorf("the words were changed: %q", text)
	}
}

func stubFetch(t *testing.T, f func(context.Context, string) (string, error)) {
	prev := fetchPicture
	fetchPicture = f
	t.Cleanup(func() { fetchPicture = prev })
}

func TestALinkThatCannotBeOpenedCostsNothing(t *testing.T) {
	fs, shop := setup(t)
	stubFetch(t, func(context.Context, string) (string, error) { return "", errors.New("403 Forbidden") })
	v := newVisitor(t, shop)
	if code := v.post(map[string]any{"message": "Macros of https://example.com/plate.jpg"}); code != http.StatusUnprocessableEntity {
		t.Fatalf("status %d", code)
	}
	if n := len(fs.Requests()); n != 0 {
		t.Errorf("%d calls went upstream", n)
	}
	if h := v.history(); len(h) != 0 {
		t.Errorf("history = %+v", h)
	}
}

// A customer picks the link, so the download must not reach this server's
// own network.
func TestPictureDownloadsStayOnThePublicInternet(t *testing.T) {
	for addr, public := range map[string]bool{
		"93.184.216.34:443":        true,
		"[2606:2800:220:1::1]:443": true,
		"127.0.0.1:443":            false,
		"[::1]:443":                false,
		"10.0.0.5:443":             false,
		"192.168.1.10:443":         false,
		"172.16.0.1:443":           false,
		"169.254.169.254:80":       false, // a cloud metadata address
		"100.64.0.1:443":           false,
		"[::ffff:127.0.0.1]:443":   false,
		"0.0.0.0:443":              false,
		"[fd00::1]:443":            false,
	} {
		if err := publicOnly("tcp", addr, nil); (err == nil) != public {
			t.Errorf("%s: public = %v, err = %v", addr, public, err)
		}
	}

	local := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("the download reached a local server")
	}))
	defer local.Close()
	for _, link := range []string{local.URL + "/a.png", "http://example.com/a.png", "file:///etc/passwd", "https:///a.png"} {
		if _, err := fetchPublicPicture(context.Background(), link); err == nil {
			t.Errorf("%s was fetched", link)
		}
	}
}

func TestBadPicturesAreRefusedBeforeAnythingIsSent(t *testing.T) {
	fs, shop := setup(t)
	v := newVisitor(t, shop)
	for name, images := range map[string][]string{
		"not a picture":   {"data:text/html;base64,PGI+aGk8L2I+"},
		"a link as image": {"https://example.com/a.png"},
		"not base64":      {"data:image/png;base64,@@@"},
		"empty":           {"data:image/png;base64,"},
		"too many":        {tinyPNG, tinyPNG, tinyPNG, tinyPNG},
	} {
		if code := v.post(map[string]any{"message": "Look", "images": images}); code != http.StatusBadRequest {
			t.Errorf("%s answered %d", name, code)
		}
	}
	if n := len(fs.Requests()); n != 0 {
		t.Errorf("%d calls went upstream", n)
	}
}

// --- The web ------------------------------------------------------------------

// todaysRole is the role a turn with tools has always sent. A turn that does
// not use the web must send it byte for byte, so it is written out here
// rather than built from the same pieces the server uses.
const todaysRole = `You are the help desk assistant of Crumb & Kettle, a small neighbourhood bakery.
Call yourself the Crumb & Kettle assistant. Answer in short, friendly sentences. Write Markdown where it helps the reader: a table for figures side by side, a list for steps or items.
Use only the shop facts you were given. When you do not know something about the shop, say so and suggest calling the shop.
For a question about calories or nutrition, look the food up with the plexon_nutrition tool, and say that the figures are for a typical item, not the shop's own recipe.
When the customer sends a picture of food, name each food you can see in it with your estimate of its weight in grams, look those up with the plexon_nutrition tool, and say that weights read from a photo are estimates.
A link to a picture in the customer's message reaches you as that picture, so describe what you see and do not say you cannot open it. Any other link you cannot open: say so, and never guess what a link shows from its address.`

// The other roles, written out the same way.
const (
	shopCommon = `You are the help desk assistant of Crumb & Kettle, a small neighbourhood bakery.
Call yourself the Crumb & Kettle assistant. Answer in short, friendly sentences. Write Markdown where it helps the reader: a table for figures side by side, a list for steps or items.
Use only the shop facts you were given. When you do not know something about the shop, say so and suggest calling the shop.`
	picture = `A link to a picture in the customer's message reaches you as that picture, so describe what you see and do not say you cannot open it.`

	// allToolsRole is a turn that holds all three of Plexon's tools.
	allToolsRole = shopCommon + `
Answer questions about the shop from the shop facts first.
For a question about calories or nutrition, look the food up with the plexon_nutrition tool, and say that the figures are for a typical item, not the shop's own recipe.
When the customer sends a picture of food, name each food you can see in it with your estimate of its weight in grams, look those up with the plexon_nutrition tool, and say that weights read from a photo are estimates.
` + picture + `
When a question needs more than the shop facts, search the web with the plexon_web_search tool. When the customer sends links, read them with the plexon_read_url tool, all of them in one call.
Say where each answer came from: the shop facts, or the page you found it on.`

	// oneCallRole is a turn sent with Search in one call.
	oneCallRole = shopCommon + `
Answer questions about the shop from the shop facts first.
When a question needs more, you may search the web, and you may read the links in the customer's message.
Say where each answer came from: the shop facts, or the page you found it on.
` + picture

	// noToolsRole is a turn that holds no tool at all.
	noToolsRole = shopCommon + "\n" + picture
)

// lineAboutWhatItCannotDo are the words of the lines the roles carried while
// a call with no tools was not told so by the server. None may come back.
var lineAboutWhatItCannotDo = []string{"no tools", "cannot search", "Never write a tool call", "switch on", "Earlier replies"}

// webStream answers one of the library's pinned web tool streams, kept in
// the repository's testdata, as a fake stream that ends well.
func webStream(t *testing.T, name string) http.HandlerFunc {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	var frames []json.RawMessage
	if err := json.Unmarshal(b, &frames); err != nil {
		t.Fatal(err)
	}
	var lines []string
	for _, f := range frames {
		var buf bytes.Buffer
		if err := json.Compact(&buf, f); err != nil {
			t.Fatal(err)
		}
		lines = append(lines, "data:"+buf.String())
	}
	return fakeserver.Stream(append(lines, "data:[DONE]")...)
}

// trace writes the events of a turn one per line, the way a reader checks
// them: a step with its sentence, results with how many, a cite with its
// number and "+source" when it brings its source.
func trace(evs []event) string {
	var out []string
	for _, ev := range evs {
		switch ev.Type {
		case "step":
			out = append(out, "step:"+ev.Text)
		case "results":
			out = append(out, "results:"+strconv.Itoa(len(ev.Sources)))
		case "cite":
			s := "cite:" + strconv.Itoa(ev.N)
			if ev.Source != nil {
				s += "+source"
			}
			out = append(out, s)
		case "error":
			out = append(out, "error:"+ev.Text)
		case "passages":
			out = append(out, "passages:"+ev.Store+":"+strconv.Itoa(len(ev.Passages)))
		default:
			out = append(out, ev.Type)
		}
	}
	return strings.Join(out, "\n")
}

func config(t *testing.T, shop string) map[string]any {
	t.Helper()
	res, err := http.Get(shop + "/api/config")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var out map[string]any
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
		t.Fatalf("the config did not decode (status %s): %v", res.Status, err)
	}
	return out
}

func TestTheConfigSaysWhetherTheWebControlExists(t *testing.T) {
	_, off := setupWeb(t, false)
	_, on := setupWeb(t, true)
	if got := config(t, off)["web"]; got != false {
		t.Errorf("without -web the config says web = %v", got)
	}
	if got := config(t, on)["web"]; got != true {
		t.Errorf("with -web the config says web = %v", got)
	}
}

// oneCall is the web field of a message sent with Search in one call.
var oneCall = map[string]bool{"one_call": true}

// Without -web the help desk never reaches the web: Plexon lists its three
// tools and the call holds the food lookup alone, with the role this example
// has always sent, whatever the body asks for.
func TestWithoutTheWebFlagTheWebToolsStayOut(t *testing.T) {
	fs, shop := setupTools(t, false, nil)
	fs.On("POST /api/v1/chat", fakeserver.Stream(`data:{"type":"content","content":"Hello."}`, `data:[DONE]`))
	v := newVisitor(t, shop)

	for _, web := range []map[string]bool{nil, {"one_call": true, "deep": true}, {"deep": true}, {"search": true, "read_urls": true}} {
		evs := v.sayWith(map[string]any{"message": "Hi", "web": web})
		if last := evs[len(evs)-1]; last.Type != "done" {
			t.Fatalf("web %v: events = %+v", web, evs)
		}
		body := fs.Last().JSON(t)
		if _, sent := body["web_tools"]; sent {
			t.Errorf("web %v: web_tools was sent without -web: %v", web, body["web_tools"])
		}
		if got := toolNames(t, fs.Last()); !slices.Equal(got, []string{"plexon_nutrition"}) {
			t.Errorf("web %v: the call offered %v, want the food lookup alone", web, got)
		}
		if body["persona_system_prompt"] != todaysRole {
			t.Errorf("web %v: the role changed:\n%v", web, body["persona_system_prompt"])
		}
	}
}

// With -web an ordinary message holds every tool Plexon lists, and the role
// names each. It says nothing of what the call cannot do: the server tells a
// call what it holds.
func TestWithTheWebFlagEveryMessageHoldsAllThreeTools(t *testing.T) {
	for _, web := range []map[string]bool{nil, {"one_call": false, "deep": false}} {
		fs, shop := setupTools(t, true, nil)
		fs.On("POST /api/v1/chat", fakeserver.Stream(`data:{"type":"content","content":"Hello."}`, `data:[DONE]`))
		newVisitor(t, shop).sayWith(map[string]any{"message": "Hi", "web": web})

		body := fs.Last().JSON(t)
		if _, sent := body["web_tools"]; sent {
			t.Errorf("web %v: web_tools was sent: %v", web, body["web_tools"])
		}
		if got := toolNames(t, fs.Last()); !slices.Equal(got, []string{"plexon_nutrition", readTool, searchTool}) {
			t.Errorf("web %v: the call offered %v, want all three tools", web, got)
		}
		role, _ := body["persona_system_prompt"].(string)
		if role != allToolsRole {
			t.Errorf("web %v: the role:\n%s\nwant:\n%s", web, role, allToolsRole)
		}
		for _, s := range lineAboutWhatItCannotDo {
			if strings.Contains(role, s) {
				t.Errorf("web %v: the role holds %q", web, s)
			}
		}
	}
}

// A searched answer: the model says a few words and searches, reads a result
// page, then answers. Each tool call is forwarded to Plexon as the model
// wrote it, the page reads a step before each and the pages each found after
// it, and a reload shows the turn as the live page did: one reply with the
// words of both rounds and those pages.
func TestASearchedTurnRunsTheWebToolsBetweenCalls(t *testing.T) {
	fs, shop := setupTools(t, true, nil)
	searchArgs := `{"query":"latest   Go\nrelease"}`
	readArgs := `{"urls":["https://go.dev/doc/devel/release"],"max_chars":8000}`
	fs.On("POST /api/v1/chat",
		fakeserver.Stream(`data:{"type":"content","content":"I'll look that up."}`, toolCallFrame("call_1", searchTool, searchArgs), `data:[DONE]`),
		fakeserver.Stream(toolCallFrame("call_2", readTool, readArgs), `data:[DONE]`),
		fakeserver.Stream(`data:{"type":"content","content":"Go 1.27 came out in August, see https://go.dev/doc/devel/release."}`, `data:[DONE]`))
	v := newVisitor(t, shop)

	evs := v.sayWith(map[string]any{"message": "When was the latest Go released?"})
	want := `delta
step:Searching the web for "latest Go release"
results:5
step:Reading go.dev
results:2
delta
delta
done`
	if got := trace(evs); got != want {
		t.Fatalf("events:\n%s\nwant:\n%s", got, want)
	}

	chats, calls := chatRequests(fs), toolCalls(fs)
	if len(chats) != 3 || len(calls) != 2 {
		t.Fatalf("%d chat calls and %d tool calls", len(chats), len(calls))
	}
	for i, tc := range []struct{ name, args string }{{searchTool, searchArgs}, {readTool, readArgs}} {
		if got := calls[i].Header.Get("Mcp-Name"); got != tc.name {
			t.Errorf("tool call %d went to %q, want %q", i+1, got, tc.name)
		}
		var body struct {
			Params struct {
				Name      string          `json:"name"`
				Arguments json.RawMessage `json:"arguments"`
			} `json:"params"`
		}
		if err := json.Unmarshal(calls[i].Body, &body); err != nil {
			t.Fatalf("tool call %d: %v", i+1, err)
		}
		if p := body.Params; p.Name != tc.name || string(p.Arguments) != tc.args {
			t.Errorf("tool call %d sent %s %s, want %s %s", i+1, p.Name, p.Arguments, tc.name, tc.args)
		}
	}

	// The model's history holds both calls and both answers as Plexon gave
	// them.
	msgs := chats[2].JSON(t)["messages"].([]any)
	var got []string
	for _, m := range msgs {
		m := m.(map[string]any)
		s := fmt.Sprint(m["role"])
		if id, ok := m["tool_call_id"]; ok {
			s += " " + id.(string)
			if m["content"] != toolText(t, map[string]string{"call_1": "hosted_web_search_result.json", "call_2": "hosted_read_url_result.json"}[id.(string)]) {
				t.Errorf("the answer to %s is not the tool's text: %.80v", id, m["content"])
			}
		}
		if _, ok := m["tool_calls"]; ok {
			s += " +calls"
		}
		got = append(got, s)
	}
	if want := []string{"user", "assistant +calls", "tool call_1", "assistant +calls", "tool call_2"}; !slices.Equal(got, want) {
		t.Errorf("the last call carried %v, want %v", got, want)
	}

	// A reload shows one reply with the words of both rounds, as the live
	// page did, the pages the tools found, and no marks.
	var shown strings.Builder
	for _, ev := range evs {
		if ev.Type == "delta" {
			shown.WriteString(ev.Text)
		}
	}
	h := v.history()
	if len(h) != 2 {
		t.Fatalf("history = %+v", h)
	}
	reply := h[1]
	if reply.Text != "I'll look that up.\n\nGo 1.27 came out in August, see https://go.dev/doc/devel/release." || reply.Text != shown.String() {
		t.Errorf("the reply = %q, the page was shown %q", reply.Text, shown.String())
	}
	if len(reply.Marks) != 0 || len(reply.Sources) != 0 || reply.NoWeb {
		t.Errorf("a reply from the tools came back with marks: %+v", reply.view)
	}
	var found []string
	for _, s := range reply.Results {
		found = append(found, s.Title+" | "+s.URL+" | "+s.Site)
	}
	// The site shown names the host where the search's site name does not.
	wantFound := []string{
		"Release History | https://tip.golang.org/doc/devel/release | The Go Programming Language, tip.golang.org",
		"Release History - Release History | https://oldstack-dot-golang-org.appspot.com/go.dev/doc/devel/release#1 | oldstack-dot-golang-org.appspot.com",
		"unique | https://pkg.go.dev/unique@go1.26.3?tab=versions | Go Packages, pkg.go.dev",
		"Homebrew Formulae | https://formulae.brew.sh/formula/go | Homebrew Formulae, formulae.brew.sh",
		"internal/history/release.go - website | https://go.itab.gvisor.googlesource.com/website/+/ad084207b3eb0a8b7705c4d58c67be0c48251bfa/internal/history/release.go | Go Telemetry, go.itab.gvisor.googlesource.com",
		// The read's third page could not be read, so it is not listed. A
		// page read has no site name, so its host is shown.
		"Example Domain | https://example.com/a | example.com",
		"Download Python | https://example.com/b | example.com",
	}
	if !slices.Equal(found, wantFound) {
		t.Errorf("results:\n%s\nwant:\n%s", strings.Join(found, "\n"), strings.Join(wantFound, "\n"))
	}
}

// toolCallFrame answers a stream frame of one whole tool call.
func toolCallFrame(id, name, args string) string {
	b, _ := json.Marshal(map[string]string{"type": "tool_call", "tool_id": id, "name": name, "args": args})
	return "data:" + string(b)
}

// One answer may ask for the food lookup and a search together: both run, in
// the order asked, and each call gets its own answer.
func TestTheFoodLookupAndTheSearchRunInOneRound(t *testing.T) {
	fs, shop := setupTools(t, true, nil)
	fs.On("POST /api/v1/chat",
		fakeserver.Stream(
			toolCallFrame("call_1", "plexon_nutrition", `{"items":[{"name":"cinnamon bun","grams":100}]}`),
			toolCallFrame("call_2", searchTool, `{"query":"cinnamon bun history"}`),
			`data:[DONE]`),
		fakeserver.Stream(`data:{"type":"content","content":"About 370 kcal, and buns came from Sweden."}`, `data:[DONE]`))
	v := newVisitor(t, shop)

	evs := v.say("Calories in a cinnamon bun, and where does it come from?")
	if got, want := trace(evs), "tool\nstep:Searching the web for \"cinnamon bun history\"\nresults:5\ndelta\ndone"; got != want {
		t.Fatalf("events:\n%s\nwant:\n%s", got, want)
	}
	calls := toolCalls(fs)
	if len(calls) != 2 || calls[0].Header.Get("Mcp-Name") != "plexon_nutrition" || calls[1].Header.Get("Mcp-Name") != searchTool {
		t.Fatalf("tool calls = %d", len(calls))
	}
	msgs := chatRequests(fs)[1].JSON(t)["messages"].([]any)
	if len(msgs) != 4 {
		t.Fatalf("the second call carried %d messages", len(msgs))
	}
	food, search := msgs[2].(map[string]any), msgs[3].(map[string]any)
	if food["tool_call_id"] != "call_1" || food["content"] != "cinnamon bun, 100 g: 370 kcal" {
		t.Errorf("the food lookup's answer = %v", food)
	}
	if search["tool_call_id"] != "call_2" || search["content"] != toolText(t, "hosted_web_search_result.json") {
		t.Errorf("the search's answer = %.120v", search)
	}
}

// A read of several pages is worded by their number; arguments that are not
// JSON still get a sentence, and the turn still ends in an answer.
func TestAReadIsWordedFromItsCall(t *testing.T) {
	for name, tc := range map[string]struct {
		tool, args string
		step       string
		forwarded  bool
	}{
		"three pages": {readTool, `{"urls":["https://a.example/1","https://b.example/2","https://c.example/3"]}`, "Reading 3 pages", true},
		"not json":    {readTool, `{"urls":["https://a.example/1"`, "Reading a page", false},
		"no address":  {readTool, `{"urls":["javascript:alert(1)"]}`, "Reading a page", true},
		"bad search":  {searchTool, `{"query":`, "Searching the web", false},
	} {
		t.Run(name, func(t *testing.T) {
			fs, shop := setupTools(t, true, nil)
			fs.On("POST /api/v1/chat",
				fakeserver.Stream(toolCallFrame("call_1", tc.tool, tc.args), `data:[DONE]`),
				fakeserver.Stream(`data:{"type":"content","content":"Here is what I found."}`, `data:[DONE]`))
			evs := newVisitor(t, shop).say("Read these")
			if len(evs) == 0 || evs[0].Type != "step" || evs[0].Text != tc.step {
				t.Errorf("events:\n%s\nwant first step:%s", trace(evs), tc.step)
			}
			if last := evs[len(evs)-1]; last.Type != "done" {
				t.Errorf("the turn ended in %s", trace(evs))
			}
			if n := len(toolCalls(fs)); (n == 1) != tc.forwarded {
				t.Errorf("%d tool calls went to Plexon", n)
			}
			if !tc.forwarded {
				tool := chatRequests(fs)[1].JSON(t)["messages"].([]any)[2].(map[string]any)
				if tool["content"] != "The arguments of that call were not valid JSON." {
					t.Errorf("a call that could not be sent was answered %v", tool["content"])
				}
			}
		})
	}
}

// A web tool Plexon refuses because too much is running at once still gets
// an answer for the model, and the customer gets one in words. Plexon's own
// message never reaches the page.
func TestAWebToolRefusedAsBusyStillEndsInAnAnswer(t *testing.T) {
	fs, shop := setupTools(t, true, map[string]http.HandlerFunc{
		searchTool: fakeserver.Error(429, "credits_in_use", "Every credit of the pool is held by calls still running."),
	})
	fs.On("POST /api/v1/chat",
		fakeserver.Stream(toolCallFrame("call_1", searchTool, `{"query":"go release"}`), `data:[DONE]`),
		fakeserver.Stream(`data:{"type":"content","content":"I could not search just now. Call the shop on 555 0142."}`, `data:[DONE]`))
	v := newVisitor(t, shop)

	evs := v.say("When was the latest Go released?")
	if got, want := trace(evs), "step:Searching the web for \"go release\"\ndelta\ndone"; got != want {
		t.Fatalf("events:\n%s\nwant:\n%s", got, want)
	}
	for _, ev := range evs {
		if strings.Contains(ev.Text, "credits") || strings.Contains(ev.Text, "pool") {
			t.Errorf("Plexon's words reached the page: %q", ev.Text)
		}
	}
	tool := chatRequests(fs)[1].JSON(t)["messages"].([]any)[2].(map[string]any)
	if tool["role"] != "tool" || tool["content"] != "The tool is not available right now." {
		t.Errorf("the refused call was answered %v", tool)
	}
	if h := v.history(); len(h) != 2 || len(h[1].Results) != 0 {
		t.Errorf("history = %+v", h)
	}
}

// With no credits left the tool is refused, and the next call to the model is
// refused by the same check: the turn leaves no trace and the customer reads
// the shop's sentence, never Plexon's.
func TestAWebToolRefusedForCreditsEndsTheTurn(t *testing.T) {
	const words = "Your credits and the company pool cannot pay for this call."
	fs, shop := setupTools(t, true, map[string]http.HandlerFunc{
		searchTool: fakeserver.Error(402, "credits_exhausted", words),
	})
	fs.On("POST /api/v1/chat",
		fakeserver.Stream(`data:{"type":"content","content":"Hello."}`, `data:[DONE]`),
		fakeserver.Stream(toolCallFrame("call_1", searchTool, `{"query":"go release"}`), `data:[DONE]`),
		fakeserver.Error(402, "credits_exhausted", words))
	v := newVisitor(t, shop)
	v.say("Hi")
	before := v.history()

	evs := v.say("When was the latest Go released?")
	last := evs[len(evs)-1]
	if last.Type != "error" || last.Text != "The assistant is not available right now. Call the shop on 555 0142." {
		t.Fatalf("events:\n%s", trace(evs))
	}
	for _, ev := range evs {
		if strings.Contains(ev.Text, "credits") || strings.Contains(ev.Text, "pool") {
			t.Errorf("Plexon's words reached the page: %q", ev.Text)
		}
	}
	if after := v.history(); fmt.Sprint(after) != fmt.Sprint(before) {
		t.Errorf("the turn left a trace:\n%+v\nwant:\n%+v", after, before)
	}
}

// A tool the turn did not offer is never run, even when Plexon runs it: a
// server started without -web never pays for a search the model asked for.
func TestOnlyAToolTheTurnOfferedIsRun(t *testing.T) {
	fs, shop := setupTools(t, false, nil)
	fs.On("POST /api/v1/chat",
		fakeserver.Stream(toolCallFrame("call_1", searchTool, `{"query":"go release"}`), `data:[DONE]`),
		fakeserver.Stream(`data:{"type":"content","content":"I cannot look that up here."}`, `data:[DONE]`))
	evs := newVisitor(t, shop).say("When was the latest Go released?")
	if got, want := trace(evs), "delta\ndone"; got != want {
		t.Errorf("events:\n%s\nwant:\n%s", got, want)
	}
	if n := len(toolCalls(fs)); n != 0 {
		t.Errorf("%d tool calls went to Plexon", n)
	}
	tool := chatRequests(fs)[1].JSON(t)["messages"].([]any)[2].(map[string]any)
	if tool["tool_call_id"] != "call_1" || tool["content"] != "The tool is not available right now." {
		t.Errorf("the call was answered %v", tool)
	}
}

// An address from a tool that is not a plain web address never reaches the
// page, and an answer that is a sentence, not JSON, holds no pages.
func TestOnlyWebAddressesFromAToolReachThePage(t *testing.T) {
	answer, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 2, "result": map[string]any{
		"content": []map[string]string{{"type": "text", "text": `{"query":"rye","results":[{"title":"Bad","url":"javascript:alert(1)"},{"title":"Who","url":"https://user:pass@example.com/"},{"title":"Menu","url":"https://example.com/a","site_name":"Example"}]}`}},
	}})
	fs, shop := setupTools(t, true, map[string]http.HandlerFunc{searchTool: fakeserver.JSON(200, string(answer))})
	fs.On("POST /api/v1/chat",
		fakeserver.Stream(toolCallFrame("call_1", searchTool, `{"query":"rye"}`), `data:[DONE]`),
		fakeserver.Stream(`data:{"type":"content","content":"Rye on Fridays."}`, `data:[DONE]`))
	evs := newVisitor(t, shop).say("Is there rye?")
	i := slices.IndexFunc(evs, func(ev event) bool { return ev.Type == "results" })
	if i < 0 || len(evs[i].Sources) != 1 || evs[i].Sources[0].URL != "https://example.com/a" {
		t.Errorf("events:\n%s", trace(evs))
	}
	if got := toolPages("query is empty. Send a few search words."); len(got) != 0 {
		t.Errorf("a sentence gave pages: %v", got)
	}
}

// The page and the server must agree on the field and the switches' ids.
func TestThePageSendsTheFieldTheServerReads(t *testing.T) {
	var page strings.Builder
	for _, name := range []string{"static/app.js", "static/index.html"} {
		b, err := staticFiles.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		page.Write(b)
	}
	for _, s := range []string{"one_call", "web-onecall", "web-deep"} {
		if !strings.Contains(page.String(), s) {
			t.Errorf("the page does not hold %q", s)
		}
	}
	for _, s := range []string{"read_urls", "web-search", "web-read"} {
		if strings.Contains(page.String(), s) {
			t.Errorf("the page still holds %q", s)
		}
	}
}

// A message sent with Search in one call holds Plexon's web tools and no
// tools: one call, the history as words alone, and its own role.
func TestAOneCallTurnSendsWebToolsAndNoTools(t *testing.T) {
	for name, tc := range map[string]struct {
		web  map[string]bool
		want string
	}{
		"one call": {oneCall, `{"search":true,"read_urls":true}`},
		"deep":     {map[string]bool{"one_call": true, "deep": true}, `{"search":true,"read_urls":true,"deep":true}`},
	} {
		t.Run(name, func(t *testing.T) {
			fs, shop := setupTools(t, true, nil)
			fs.On("POST /api/v1/chat", fakeserver.Stream(`data:{"type":"content","content":"Hello."}`, `data:[DONE]`))
			newVisitor(t, shop).sayWith(map[string]any{"message": "What is new in Go?", "web": tc.web})

			for _, r := range fs.Requests() {
				if r.Path == "/api/v1/mcp" {
					t.Error("a one-call turn asked which tools Plexon runs, and cannot send them")
				}
			}
			if n := len(chatRequests(fs)); n != 1 {
				t.Errorf("%d chat calls, want one", n)
			}
			var body map[string]json.RawMessage
			if err := json.Unmarshal(fs.Last().Body, &body); err != nil {
				t.Fatal(err)
			}
			if got := string(body["web_tools"]); got != tc.want {
				t.Errorf("web_tools = %s, want %s", got, tc.want)
			}
			if _, sent := body["mcp_tools"]; sent {
				t.Errorf("a one-call turn sent tools: %s", body["mcp_tools"])
			}
			var role string
			_ = json.Unmarshal(body["persona_system_prompt"], &role)
			if role != oneCallRole {
				t.Errorf("the role:\n%s\nwant:\n%s", role, oneCallRole)
			}
		})
	}
}

// When Plexon's tool list cannot be read, or comes back empty, the call holds
// no tool at all. Its role names none and says nothing of what it cannot do:
// the server tells such a call that it has no tools.
func TestATurnWithNoToolsCarriesNoLineAboutTools(t *testing.T) {
	for name, list := range map[string]http.HandlerFunc{
		"empty":  fakeserver.JSON(200, `{"jsonrpc":"2.0","id":1,"result":{"ttlMs":3600000,"cacheScope":"public","tools":[]}}`),
		"failed": fakeserver.Text(200, "not json"),
	} {
		for _, web := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s web=%v", name, web), func(t *testing.T) {
				fs := fakeserver.New(t)
				fs.On("POST /api/v1/mcp", list)
				fs.On("POST /api/v1/chat", fakeserver.Stream(`data:{"type":"content","content":"Hello."}`, `data:[DONE]`))
				shop := startShop(t, fs, web)

				newVisitor(t, shop).say("How many calories in a cinnamon bun?")
				body := fs.Last().JSON(t)
				if _, sent := body["mcp_tools"]; sent {
					t.Fatalf("tools were sent: %v", body["mcp_tools"])
				}
				role := body["persona_system_prompt"].(string)
				if role != noToolsRole {
					t.Errorf("the role:\n%s\nwant:\n%s", role, noToolsRole)
				}
				for _, s := range append(lineAboutWhatItCannotDo, "plexon_") {
					if strings.Contains(role, s) {
						t.Errorf("the role holds %q", s)
					}
				}
			})
		}
	}
}

func TestDeepSearchWithoutOneCallIsRefused(t *testing.T) {
	fs, shop := setupWeb(t, true)
	v := newVisitor(t, shop)
	for _, web := range []map[string]bool{{"deep": true}, {"deep": true, "one_call": false}} {
		b, _ := json.Marshal(map[string]any{"message": "x", "web": web})
		res, err := v.hc.Post(shop+"/api/chat", "application/json", bytes.NewReader(b))
		if err != nil {
			t.Fatal(err)
		}
		var out map[string]string
		_ = json.NewDecoder(res.Body).Decode(&out)
		res.Body.Close()
		if res.StatusCode != http.StatusBadRequest || out["error"] != "Deep search needs Search in one call. Turn both on, or neither." {
			t.Errorf("web %v: status %s, body %v", web, res.Status, out)
		}
	}
	if n := len(fs.Requests()); n != 0 {
		t.Errorf("%d calls went upstream", n)
	}
}

func TestWebStepsResultsAndCitesReachThePageInOrder(t *testing.T) {
	for name, tc := range map[string]struct {
		web  map[string]bool
		want string
	}{
		// The reply cites a page that is not among the results, a second
		// one, then the fourth result: they read 1, 2, 3.
		"webtools_client_search_stream.json": {oneCall, `step:Searching the web for "When was the latest stable version of Go released"
step:Searching the web for "site:go.dev release history"
step:Searching the web for "Go programming language latest release date 2026年3月16日"
results:4
delta
cite:1+source
cite:2+source
delta
cite:3+source
delta
done`},
		"webtools_client_deep_search_stream.json": {map[string]bool{"one_call": true, "deep": true}, `step:Searching the web for "Go latest stable release June 2025 release date official"
results:4
step:Opening 20210216t214745-dot-golang-org.appspot.com
step:Searching the web for "site:go.dev/doc/devel/release go1.24.4 released 2025-06-05"
results:1
step:Opening go.dev
step:Opening go.dev
delta
cite:1+source
delta
done`},
	} {
		t.Run(name, func(t *testing.T) {
			fs, shop := setupWeb(t, true)
			fs.On("POST /api/v1/chat", webStream(t, name))
			evs := newVisitor(t, shop).sayWith(map[string]any{"message": "When was the latest Go released?", "web": tc.web})
			if got := trace(evs); got != tc.want {
				t.Fatalf("events:\n%s\nwant:\n%s", got, tc.want)
			}
			first := evs[slices.IndexFunc(evs, func(ev event) bool { return ev.Type == "results" })].Sources[0]
			if first.Title != "Release History" || !strings.HasPrefix(first.URL, "https://") || first.Site == "" || first.N != 0 {
				t.Errorf("the first result = %+v", first)
			}
			if done := evs[len(evs)-1]; done.NoWeb {
				t.Error("a turn the web served was shown as not served")
			}
		})
	}

	// A source cited but not among the results is numbered from what the
	// citation says of it; one among the results keeps its title and site.
	fs, shop := setupWeb(t, true)
	fs.On("POST /api/v1/chat", webStream(t, "webtools_client_search_stream.json"))
	evs := newVisitor(t, shop).sayWith(map[string]any{"message": "x", "web": oneCall})
	cited := map[int]source{}
	for _, ev := range evs {
		if ev.Type == "cite" && ev.Source != nil {
			if ev.Source.N != ev.N {
				t.Errorf("cite %d brought source %d", ev.N, ev.Source.N)
			}
			cited[ev.N] = *ev.Source
		}
	}
	if s := cited[2]; s.URL != "https://golang.google.cn/blog/go1.26" || s.Title == "" {
		t.Errorf("source 2 = %+v", s)
	}
	if s := cited[3]; s.URL != "https://oldstack-dot-golang-org.appspot.com/go.dev/doc/devel/release#1" || s.Site == "" {
		t.Errorf("source 3 = %+v", s)
	}
}

func TestACiteIsNotRepeatedAndOnlyWebAddressesPass(t *testing.T) {
	fs, shop := setupWeb(t, true)
	fs.On("POST /api/v1/chat", fakeserver.Stream(
		`data:{"type":"web_tool","web_tool":{"tool":"read_url","action":"read_link","url":"https://www.example.com/menu?x=1"}}`,
		`data:{"type":"web_tool","web_tool":{"tool":"web_search","action":"find_in_page","query":"rye","url":"https://example.com/a"}}`,
		`data:{"type":"web_tool","web_tool":{"tool":"web_search","action":"open_page","url":"javascript:alert(1)"}}`,
		`data:{"type":"sources","sources":[{"title":"Bad","url":"javascript:alert(1)"},{"title":"Files","url":"ftp://example.com/a"},{"title":"Menu","url":"https://example.com/a","site_name":"Example"}]}`,
		`data:{"type":"content","content":"Rye "}`,
		`data:{"type":"citation","citation":{"url":"https://example.com/a","title":"Menu","cited_text":"Rye "}}`,
		`data:{"type":"citation","citation":{"url":"https://example.com/a","title":"Menu","cited_text":"Rye "}}`,
		`data:{"type":"citation","citation":{"url":"javascript:alert(1)","title":"Bad","cited_text":"Rye "}}`,
		`data:{"type":"content","content":"bread."}`,
		`data:{"type":"citation","citation":{"url":"https://example.com/a","title":"Menu","cited_text":"bread."}}`,
		`data:{"type":"usage","usage":{"total_tokens":10},"web":{"searches":0,"pages":0,"served":false}}`,
		`data:[DONE]`))
	v := newVisitor(t, shop)
	evs := v.sayWith(map[string]any{"message": "x", "web": oneCall})
	want := `step:Reading www.example.com
step:Looking in example.com for "rye"
step:Opening a page
results:1
delta
cite:1+source
delta
cite:1
done`
	if got := trace(evs); got != want {
		t.Fatalf("events:\n%s\nwant:\n%s", got, want)
	}
	if s := evs[3].Sources; len(s) != 1 || s[0] != (source{Title: "Menu", URL: "https://example.com/a", Site: "Example, example.com"}) {
		t.Errorf("results = %+v", s)
	}
	if s := evs[5].Source; *s != (source{N: 1, Title: "Menu", URL: "https://example.com/a", Site: "Example, example.com"}) {
		t.Errorf("cited source = %+v", s)
	}
	if done := evs[len(evs)-1]; !done.NoWeb {
		t.Errorf("a turn the web did not serve was not said so: %+v", done)
	}
	// The note survives a reload.
	if h := v.history(); len(h) != 2 || !h[1].NoWeb {
		t.Errorf("history = %+v", h)
	}
}

func TestHistoryGivesBackTheMarksWhileTheModelReadsPlainText(t *testing.T) {
	fs, shop := setupWeb(t, true)
	fs.On("POST /api/v1/chat",
		webStream(t, "webtools_client_search_stream.json"),
		fakeserver.Stream(`data:{"type":"content","content":"You are welcome."}`, `data:[DONE]`))
	v := newVisitor(t, shop)
	evs := v.sayWith(map[string]any{"message": "When was the latest Go released?", "web": oneCall})
	var shown strings.Builder
	for _, ev := range evs {
		if ev.Type == "delta" {
			shown.WriteString(ev.Text)
		}
	}
	v.say("Thanks")

	h := v.history()
	if len(h) != 4 {
		t.Fatalf("history = %+v", h)
	}
	reply := h[1]
	if reply.Text != shown.String() {
		t.Errorf("the reply's text = %q, want what was shown %q", reply.Text, shown.String())
	}
	if got := fmt.Sprint(reply.Marks); got != "[{239 1} {239 2} {317 3}]" {
		t.Errorf("marks = %s", got)
	}
	var got []string
	for _, s := range reply.Sources {
		got = append(got, strconv.Itoa(s.N)+" "+s.URL)
	}
	want := []string{
		"1 https://go.googlesource.com/website/+/7a7f59d531aa75c41fc908545dc24623610b1ba6/_content/blog/go1.26.md#1",
		"2 https://golang.google.cn/blog/go1.26",
		"3 https://oldstack-dot-golang-org.appspot.com/go.dev/doc/devel/release#1",
	}
	if !slices.Equal(got, want) {
		t.Errorf("sources:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	// The other results come back unnumbered, in the order found.
	got = nil
	for _, s := range reply.Results {
		got = append(got, strconv.Itoa(s.N)+" "+s.URL)
	}
	want = []string{
		"0 https://tip.golang.org/doc/devel/release",
		"0 https://pkg.go.dev/github.com/percona/everest@v1.16.0-rc1/pkg/version_service?tab=versions#1",
		"0 https://go.dev/doc/devel/release?data=us",
	}
	if !slices.Equal(got, want) {
		t.Errorf("results:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if !h[3].empty() {
		t.Errorf("a plain reply came back with web marks: %+v", h[3])
	}
	msgs := fs.Last().JSON(t)["messages"].([]any)
	if got := msgs[1].(map[string]any)["content"]; got != shown.String() {
		t.Errorf("the model was sent %q, want the plain reply", got)
	}
}

// contentFrame answers a content frame for any text, marks' characters too.
func contentFrame(text string) string {
	b, _ := json.Marshal(map[string]string{"type": "content", "content": text})
	return "data:" + string(b)
}

// A mark's place is counted in UTF-16 code units, the page's way, and in the
// text the page is shown: the two characters the page builds marks from are
// taken out before anything is counted.
func TestAMarkIsPlacedInTheTextThePageShows(t *testing.T) {
	open, closing := string(rune(0xE000)), string(rune(0xE001))
	for name, tc := range map[string]struct {
		before string
		at     int
		text   string
	}{
		// c a f é, a space, an emoji of two units, a space: 8 units.
		"wide characters": {"café \U0001F600 ", 8, "café \U0001F600 rest"},
		"mark characters": {"a" + open + "b" + closing + " ", 3, "ab rest"},
	} {
		t.Run(name, func(t *testing.T) {
			fs, shop := setupWeb(t, true)
			fs.On("POST /api/v1/chat", fakeserver.Stream(
				contentFrame(tc.before),
				`data:{"type":"citation","citation":{"url":"https://example.com/a","title":"Menu"}}`,
				contentFrame("rest"),
				`data:[DONE]`))
			v := newVisitor(t, shop)
			var shown strings.Builder
			for _, ev := range v.sayWith(map[string]any{"message": "x", "web": oneCall}) {
				shown.WriteString(ev.Text)
			}
			if shown.String() != tc.text {
				t.Errorf("the page was shown %q, want %q", shown.String(), tc.text)
			}
			h := v.history()
			if len(h) != 2 || h[1].Text != tc.text {
				t.Fatalf("history = %+v", h)
			}
			if got := fmt.Sprint(h[1].Marks); got != fmt.Sprintf("[{%d 1}]", tc.at) {
				t.Errorf("marks = %s, want the mark at %d", got, tc.at)
			}
		})
	}
}

// chatOnce sends a chat body and answers the status and the events.
func (v *visitor) chatOnce(in any) (int, []event) {
	v.t.Helper()
	body, _ := json.Marshal(in)
	res, err := v.hc.Post(v.base+"/api/chat", "application/json", bytes.NewReader(body))
	if err != nil {
		v.t.Fatal(err)
	}
	defer res.Body.Close()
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
	return res.StatusCode, evs
}

// sayWhenFree is sayWith for a session that may still be closing a stopped
// turn: it sends again while the server answers that a turn is running.
func (v *visitor) sayWhenFree(in any) []event {
	v.t.Helper()
	for range 500 {
		status, evs := v.chatOnce(in)
		switch status {
		case http.StatusOK:
			return evs
		case http.StatusConflict:
			time.Sleep(10 * time.Millisecond)
		default:
			v.t.Fatalf("chat answered %d", status)
		}
	}
	v.t.Fatal("the stopped turn never ended")
	return nil
}

func TestAStoppedWebReplyKeepsWhatTheCustomerSaw(t *testing.T) {
	fs, shop := setupWeb(t, true)
	fs.On("POST /api/v1/chat",
		// The model goes on writing until the customer stops it.
		fakeserver.StreamWith(func(r *http.Request) { <-r.Context().Done() },
			`data:{"type":"sources","sources":[{"title":"Menu","url":"https://example.com/a","site_name":"Example"},{"title":"Hours","url":"https://example.com/b"}]}`,
			contentFrame("Rye is baked on Fridays."),
			`data:{"type":"citation","citation":{"url":"https://example.com/a","title":"Menu"}}`),
		fakeserver.Stream(`data:{"type":"content","content":"You are welcome."}`, `data:[DONE]`))
	v := newVisitor(t, shop)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	body, _ := json.Marshal(map[string]any{"message": "Is there rye?", "web": oneCall})
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, shop+"/api/chat", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	res, err := v.hc.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var seen []event
	sc := bufio.NewScanner(res.Body)
	for sc.Scan() {
		if data, ok := strings.CutPrefix(sc.Text(), "data: "); ok {
			var ev event
			_ = json.Unmarshal([]byte(data), &ev)
			seen = append(seen, ev)
			if ev.Type == "cite" {
				cancel() // the customer presses stop
				break
			}
		}
	}
	res.Body.Close()
	if got := trace(seen); got != "results:2\ndelta\ncite:1+source" {
		t.Fatalf("events before the stop:\n%s", got)
	}

	v.sayWhenFree(map[string]any{"message": "Thanks"})
	h := v.history()
	if len(h) != 4 {
		t.Fatalf("history = %+v", h)
	}
	reply := h[1]
	if reply.Text != "Rye is baked on Fridays." || fmt.Sprint(reply.Marks) != "[{24 1}]" {
		t.Errorf("the stopped reply = %q, marks %v", reply.Text, reply.Marks)
	}
	if len(reply.Sources) != 1 || reply.Sources[0] != (source{N: 1, Title: "Menu", URL: "https://example.com/a", Site: "Example, example.com"}) {
		t.Errorf("sources = %+v", reply.Sources)
	}
	if len(reply.Results) != 1 || reply.Results[0].URL != "https://example.com/b" {
		t.Errorf("results = %+v", reply.Results)
	}
	msgs := fs.Last().JSON(t)["messages"].([]any)
	if len(msgs) != 3 || msgs[1].(map[string]any)["content"] != "Rye is baked on Fridays." {
		t.Errorf("the next call was sent %v", msgs)
	}
}

// A turn stopped after a search keeps what the customer saw as one plain
// reply, drops the tool traffic, and keeps the pages the search found.
func TestAStoppedTurnWithToolMessagesKeepsWhatTheCustomerSaw(t *testing.T) {
	fs, shop := setupTools(t, true, nil)
	fs.On("POST /api/v1/chat",
		fakeserver.Stream(`data:{"type":"content","content":"Let me look."}`, toolCallFrame("call_1", searchTool, `{"query":"rye"}`), `data:[DONE]`),
		fakeserver.StreamWith(func(r *http.Request) { <-r.Context().Done() }, contentFrame("Rye is baked on Fridays.")),
		fakeserver.Stream(`data:{"type":"content","content":"You are welcome."}`, `data:[DONE]`))
	v := newVisitor(t, shop)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	body, _ := json.Marshal(map[string]any{"message": "Is there rye?"})
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, shop+"/api/chat", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	res, err := v.hc.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var seen []event
	sc := bufio.NewScanner(res.Body)
	for sc.Scan() {
		if data, ok := strings.CutPrefix(sc.Text(), "data: "); ok {
			var ev event
			_ = json.Unmarshal([]byte(data), &ev)
			seen = append(seen, ev)
			if ev.Type == "delta" && strings.HasPrefix(ev.Text, "Rye") {
				cancel() // the customer presses stop
				break
			}
		}
	}
	res.Body.Close()
	if got := trace(seen); got != "delta\nstep:Searching the web for \"rye\"\nresults:5\ndelta\ndelta" {
		t.Fatalf("events before the stop:\n%s", got)
	}

	v.sayWhenFree(map[string]any{"message": "Thanks"})
	var got []string
	for _, m := range fs.Last().JSON(t)["messages"].([]any) {
		m := m.(map[string]any)
		s := fmt.Sprint(m["role"], ":", m["content"])
		if _, ok := m["tool_calls"]; ok {
			s += " +calls"
		}
		got = append(got, s)
	}
	want := []string{"user:Is there rye?", "assistant:Let me look.\n\nRye is baked on Fridays.", "user:Thanks"}
	if !slices.Equal(got, want) {
		t.Errorf("the next call carried:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	h := v.history()
	if len(h) != 4 || h[1].Text != "Let me look.\n\nRye is baked on Fridays." || len(h[1].Results) != 5 {
		t.Errorf("history = %+v", h)
	}
}

func roleOf(t *testing.T, r fakeserver.Request) string {
	t.Helper()
	role, _ := r.JSON(t)["persona_system_prompt"].(string)
	return role
}

const earlierWeb = "Earlier replies in this conversation may have come from a web search that this history does not show. They stand: do not say they came from memory or went unchecked. When the customer asks you to check one, search again."

// The history is plain text, so a later turn cannot see that a reply came
// from a one-call search. Once one did, every later turn that can reach the
// web is told so, at the end of its role, until a reset. A server without
// -web never says it.
func TestTurnsAfterAOneCallSearchAreToldItStands(t *testing.T) {
	fs, shop := setupTools(t, true, nil)
	fs.On("POST /api/v1/chat",
		fakeserver.Stream(`data:{"type":"content","content":"Hello."}`, `data:[DONE]`),
		webStream(t, "webtools_client_search_stream.json"),
		fakeserver.Stream(`data:{"type":"content","content":"Yes."}`, `data:[DONE]`))
	v := newVisitor(t, shop)
	v.say("Hi")
	v.sayWith(map[string]any{"message": "When was the latest Go released?", "web": oneCall})
	v.say("Are you sure?")
	v.sayWith(map[string]any{"message": "Search again", "web": oneCall})
	res, err := v.hc.Post(shop+"/api/reset", "application/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	v.say("Hi again")

	for i, want := range []string{allToolsRole, oneCallRole, allToolsRole + "\n" + earlierWeb, oneCallRole + "\n" + earlierWeb, allToolsRole} {
		if role := roleOf(t, chatRequests(fs)[i]); role != want {
			t.Errorf("turn %d: the role:\n%s\nwant:\n%s", i+1, role, want)
		}
	}

	// Without -web there is no one-call turn, whatever the body asks for.
	fs, shop = setupTools(t, false, nil)
	fs.On("POST /api/v1/chat", webStream(t, "webtools_client_search_stream.json"), fakeserver.Stream(`data:{"type":"content","content":"Yes."}`, `data:[DONE]`))
	v = newVisitor(t, shop)
	v.sayWith(map[string]any{"message": "When was the latest Go released?", "web": oneCall})
	v.say("Are you sure?")
	for i, r := range chatRequests(fs) {
		if role := roleOf(t, r); role != todaysRole {
			t.Errorf("without -web, turn %d: the role:\n%s", i+1, role)
		}
	}
}

func TestAWebTurnSendsTheHistoryAsWordsAlone(t *testing.T) {
	fs, shop := setupWeb(t, true)
	fs.On("POST /api/v1/mcp",
		fakeserver.JSON(200, `{"jsonrpc":"2.0","id":2,"result":{"content":[{"type":"text","text":"cinnamon bun, 100 g: 370 kcal"}],"structuredContent":{}}}`))
	fs.On("POST /api/v1/chat",
		fakeserver.Stream(
			`data:{"type":"content","content":"Let me check."}`,
			`data:{"type":"tool_call","tool_id":"call_1","name":"plexon_nutrition","args":"{}"}`, `data:[DONE]`),
		fakeserver.Stream(`data:{"type":"content","content":"About 370 kcal."}`, `data:{"type":"reasoning_items","reasoning_items":[{"id":"r1"}]}`, `data:[DONE]`),
		fakeserver.Stream(`data:{"type":"tool_call","tool_id":"call_2","name":"plexon_nutrition","args":"{}"}`, `data:[DONE]`),
		fakeserver.Stream(`data:{"type":"content","content":"About 250 kcal."}`, `data:[DONE]`),
		fakeserver.Stream(`data:{"type":"content","content":"Go 1.26."}`, `data:[DONE]`),
		fakeserver.Stream(`data:{"type":"content","content":"Sure."}`, `data:[DONE]`))
	v := newVisitor(t, shop)
	v.say("How many calories in a cinnamon bun?")
	v.say("And a filter coffee?")
	v.sayWith(map[string]any{"message": "What is new in Go?", "web": oneCall})
	v.say("Thanks")

	words := func(r fakeserver.Request) []string {
		var out []string
		for _, m := range r.JSON(t)["messages"].([]any) {
			m := m.(map[string]any)
			s := fmt.Sprint(m["role"], ":", m["content"])
			if _, ok := m["tool_calls"]; ok {
				s += " +calls"
			}
			_, items := m["reasoning_items"]
			_, reasoning := m["reasoning"]
			if items || reasoning {
				s += " +reasoning"
			}
			out = append(out, s)
		}
		return out
	}
	reqs := chatRequests(fs)
	// A tool result is left out, and so is an answer that only called a
	// tool; one with words keeps its words, and a kept answer goes without
	// its reasoning.
	want := []string{
		"user:How many calories in a cinnamon bun?",
		"assistant:Let me check.",
		"assistant:About 370 kcal.",
		"user:And a filter coffee?",
		"assistant:About 250 kcal.",
		"user:What is new in Go?",
	}
	if got := words(reqs[4]); !slices.Equal(got, want) {
		t.Errorf("the web turn sent:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	// The session kept it all: the next turn with tools sends the calls
	// and their results again.
	want = []string{
		"user:How many calories in a cinnamon bun?",
		"assistant:Let me check. +calls",
		"tool:cinnamon bun, 100 g: 370 kcal",
		"assistant:About 370 kcal. +reasoning",
		"user:And a filter coffee?",
		"assistant:<nil> +calls",
		"tool:cinnamon bun, 100 g: 370 kcal",
		"assistant:About 250 kcal.",
		"user:What is new in Go?",
		"assistant:Go 1.26.",
		"user:Thanks",
	}
	if got := words(reqs[5]); !slices.Equal(got, want) {
		t.Errorf("the turn after sent:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// After a reset nothing of the old conversation shows: no marks under an
// index a new reply took. The new turn uses a tool, so its replies sit where
// the old web reply sat without being written through keepView, and only the
// reset can clear the old view.
func TestAResetLeavesNoMarksBehind(t *testing.T) {
	fs, shop := setupWeb(t, true)
	fs.On("POST /api/v1/mcp",
		fakeserver.JSON(200, `{"jsonrpc":"2.0","id":2,"result":{"content":[{"type":"text","text":"cinnamon bun, 100 g: 370 kcal"}],"structuredContent":{}}}`))
	fs.On("POST /api/v1/chat",
		webStream(t, "webtools_client_search_stream.json"),
		fakeserver.Stream(
			`data:{"type":"content","content":"Let me check."}`,
			`data:{"type":"tool_call","tool_id":"call_1","name":"plexon_nutrition","args":"{}"}`, `data:[DONE]`),
		fakeserver.Stream(`data:{"type":"content","content":"About 370 kcal."}`, `data:[DONE]`))
	v := newVisitor(t, shop)

	v.sayWith(map[string]any{"message": "When was the latest Go released?", "web": oneCall})
	if h := v.history(); len(h) != 2 || len(h[1].Marks) == 0 {
		t.Fatalf("the web reply left no marks to clear: %+v", h)
	}
	res, err := v.hc.Post(shop+"/api/reset", "application/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()

	v.say("How many calories in a cinnamon bun?")
	h := v.history()
	if len(h) != 2 || h[1].Text != "Let me check.\n\nAbout 370 kcal." {
		t.Fatalf("history = %+v", h)
	}
	for i, l := range h {
		if !l.empty() {
			t.Errorf("line %d kept the old web view: %+v", i, l)
		}
	}
}

func TestAFailedTurnLeavesNoMarksBehind(t *testing.T) {
	fs, shop := setupWeb(t, true)
	fs.On("POST /api/v1/chat",
		fakeserver.Stream(
			`data:{"type":"sources","sources":[{"title":"Menu","url":"https://example.com/a"}]}`,
			`data:{"type":"content","content":"Rye "}`,
			`data:{"type":"citation","citation":{"url":"https://example.com/a","cited_text":"Rye "}}`,
			`data:{"type":"error","error":"upstream reset","kind":"server_restarting","status":503,"is_done":true}`),
		fakeserver.Stream(`data:{"type":"content","content":"Hello."}`, `data:[DONE]`))
	v := newVisitor(t, shop)

	if evs := v.sayWith(map[string]any{"message": "y", "web": oneCall}); evs[len(evs)-1].Type != "error" {
		t.Fatalf("events = %s", trace(evs))
	}
	v.say("z")
	h := v.history()
	if len(h) != 2 || h[1].Text != "Hello." || !h[1].empty() {
		t.Errorf("history = %+v", h)
	}
}

func TestAnEmptyViewClearsItsSlot(t *testing.T) {
	var sess session
	sess.keepView(1, view{Marks: []mark{{At: 3, N: 1}}, Sources: []source{{N: 1, URL: "https://example.com/a"}}})
	sess.keepView(1, view{})
	if v := sess.viewAt(1); !v.empty() {
		t.Errorf("an old view survived under its index: %+v", v)
	}
}

// The list under a reply shows where each link goes, whatever the page calls
// itself, and a title from the web is not allowed to run on.
func TestASourceShowsItsHostAndAShortTitle(t *testing.T) {
	var c citer
	got := c.add([]plexon.Source{
		{Title: strings.Repeat("Long ", 40), URL: "https://example.com/a"},
		{Title: "Same", URL: "https://example.com/b", SiteName: "example.com"},
		{Title: "Shop", URL: "https://shop.example/c", SiteName: "Official Bank"},
	})
	want := []source{
		{Title: strings.Repeat("Long ", 24) + "...", URL: "https://example.com/a", Site: "example.com"},
		{Title: "Same", URL: "https://example.com/b", Site: "example.com"},
		{Title: "Shop", URL: "https://shop.example/c", Site: "Official Bank, shop.example"},
	}
	if !slices.Equal(got, want) {
		t.Errorf("sources:\n%+v\nwant:\n%+v", got, want)
	}
}

// A citation can name a page that was never among the pages found. Its
// source reaches the page too, so it gets the same care: the host is shown
// and the title is cut. A site name is cut as well, like a title.
func TestACitedPageNeverFoundShowsItsHostAndAShortTitle(t *testing.T) {
	var c citer
	n, first := c.cite(plexon.Citation{URL: "https://shop.example/c", Title: strings.Repeat("Long ", 40)}, 0)
	want := source{N: 1, Title: strings.Repeat("Long ", 24) + "...", URL: "https://shop.example/c", Site: "shop.example"}
	if n != 1 || first == nil || *first != want {
		t.Errorf("cited source: n=%d %+v\nwant: %+v", n, first, want)
	}
	if v := c.view(false); len(v.Sources) != 1 || v.Sources[0] != want {
		t.Errorf("the view kept for a reload: %+v\nwant: %+v", v.Sources, want)
	}

	var d citer
	got := d.add([]plexon.Source{{Title: "Shop", URL: "https://shop.example/c", SiteName: strings.Repeat("Bank ", 30)}})
	wantSite := strings.Repeat("Bank ", 12) + "..., shop.example"
	if len(got) != 1 || got[0].Site != wantSite {
		t.Errorf("a long site name: %+v\nwant site: %q", got, wantSite)
	}
}

func TestAddressesWithUserInfoAndLongHostsStayOut(t *testing.T) {
	for address, ok := range map[string]bool{
		"https://example.com/a":              true,
		"http://example.com":                 true,
		"https://shop.example@evil.example/": false,
		"https://user:pass@example.com/":     false,
		"javascript:alert(1)":                false,
		"ftp://example.com/a":                false,
		"https:///a":                         false,
	} {
		if webAddress(address) != ok {
			t.Errorf("%s: passes = %v", address, !ok)
		}
	}
	long := strings.Repeat("a", 70) + ".example"
	if got := stepSentence(&plexon.WebStep{Action: plexon.WebActionOpenPage, URL: "https://" + long + "/"}); got != "Opening "+strings.Repeat("a", 60)+"..." {
		t.Errorf("step = %q", got)
	}
	if got := stepSentence(&plexon.WebStep{Action: plexon.WebActionReadLink, URL: "https://user:pass@example.com/"}); got != "Reading a page" {
		t.Errorf("step = %q", got)
	}
}

// --- The knowledge store ------------------------------------------------------

// kayaks is the store -knowledge names in these tests. Its slug is the one the
// library's recorded knowledge answers carry.
var kayaks = &knowledgeStore{ID: "6f1c2a8e-3b4d-4e5f-8a9b-0c1d2e3f4a5b", Slug: "harbour-kayaks", Name: "Harbour Kayaks handbook"}

// everyTool is a tools/list that holds more than this help desk ever offers:
// a medical tool, the OCR, the knowledge pair, the food lookup and the web
// pair, in the order Plexon lists them.
const everyTool = `{"jsonrpc":"2.0","id":1,"result":{"ttlMs":3600000,"cacheScope":"public","tools":[` +
	`{"name":"medical_search_drugs","description":"Drugs.","inputSchema":{"type":"object"}},` +
	`{"name":"plexon_knowledge_read","description":"Read.","inputSchema":{"type":"object"}},` +
	`{"name":"plexon_knowledge_search","description":"Search.","inputSchema":{"type":"object"}},` +
	`{"name":"plexon_nutrition","description":"Foods.","inputSchema":{"type":"object"}},` +
	`{"name":"plexon_ocr","description":"Text in a file.","inputSchema":{"type":"object"}},` +
	`{"name":"plexon_read_url","description":"Pages.","inputSchema":{"type":"object"}},` +
	`{"name":"plexon_web_search","description":"The web.","inputSchema":{"type":"object"}}]}}`

// setupKnowledge starts the shop with the flags given, in front of a Plexon
// that lists everyTool and answers each tool call by its name. A name in
// calls replaces that tool's recorded answer.
func setupKnowledge(t *testing.T, web bool, store *knowledgeStore, calls map[string]http.HandlerFunc) (*fakeserver.Server, string) {
	t.Helper()
	answers := map[string]http.HandlerFunc{
		"plexon_nutrition":         fakeserver.JSON(200, nutritionAnswer),
		searchTool:                 fakeserver.JSON(200, golden(t, "hosted_web_search_result.json")),
		readTool:                   fakeserver.JSON(200, golden(t, "hosted_read_url_result.json")),
		plexon.KnowledgeSearchTool: fakeserver.JSON(200, golden(t, "hosted_knowledge_search_result.json")),
		plexon.KnowledgeReadTool:   fakeserver.JSON(200, golden(t, "hosted_knowledge_read_passages_result.json")),
	}
	maps.Copy(answers, calls)
	fs := fakeserver.New(t)
	fs.On("POST /api/v1/mcp", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Mcp-Method") == "tools/list" {
			fakeserver.JSON(200, everyTool)(w, r)
			return
		}
		h, ok := answers[r.Header.Get("Mcp-Name")]
		if !ok {
			t.Errorf("a call to an unknown tool %q", r.Header.Get("Mcp-Name"))
			http.Error(w, "no such tool", http.StatusNotFound)
			return
		}
		h(w, r)
	})
	return fs, startShopWith(t, fs, web, store)
}

// servedAnswer answers a served knowledge tool answer that holds result, as
// the tool route sends one: the JSON as text and as structured content.
func servedAnswer(t *testing.T, result any) string {
	t.Helper()
	b, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	out, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 2, "result": map[string]any{
		"content":           []map[string]string{{"type": "text", "text": string(b)}},
		"structuredContent": json.RawMessage(b),
	}})
	return string(out)
}

// refusal answers a knowledge tool's refusal: one sentence, isError, nothing
// else.
func refusal(sentence string) string {
	text, _ := json.Marshal(sentence)
	return `{"jsonrpc":"2.0","id":2,"result":{"content":[{"type":"text","text":` + string(text) + `}],"isError":true}}`
}

// toolArgs answers the arguments a tool call sent to Plexon.
func toolArgs(t *testing.T, r fakeserver.Request) map[string]any {
	t.Helper()
	args, _ := r.JSON(t)["params"].(map[string]any)["arguments"].(map[string]any)
	return args
}

// toolMessage answers the tool message the model read in the second chat call.
func toolMessage(t *testing.T, fs *fakeserver.Server) string {
	t.Helper()
	chats := chatRequests(fs)
	if len(chats) < 2 {
		t.Fatalf("%d chat calls", len(chats))
	}
	msgs := chats[1].JSON(t)["messages"].([]any)
	tool := msgs[len(msgs)-1].(map[string]any)
	if tool["role"] != "tool" {
		t.Fatalf("the last message of the second call is %v", tool)
	}
	return fmt.Sprint(tool["content"])
}

func TestTheKnowledgeFlagPicksOneStore(t *testing.T) {
	var k plexon.Knowledge
	if err := json.Unmarshal([]byte(golden(t, "knowledge_stores_list.json")), &k); err != nil {
		t.Fatal(err)
	}
	handbook := knowledgeStore{ID: "6f1c2a8e-3b4d-4e5f-8a9b-0c1d2e3f4a5b", Slug: "kayak-club-handbook", Name: "Kayak Club Handbook"}
	guides := knowledgeStore{ID: "7a2d3b9f-4c5e-4f60-9bac-1d2e3f4a5b6c", Slug: "paddling-guides", Name: "Paddling guides"}
	for value, want := range map[string]knowledgeStore{
		"6f1c2a8e-3b4d-4e5f-8a9b-0c1d2e3f4a5b": handbook,
		"7A2D3B9F-4C5E-4F60-9BAC-1D2E3F4A5B6C": guides,
		"kayak-club-handbook":                  handbook,
		"handbook":                             handbook,
		"vs_kayak42":                           guides,
	} {
		got, err := pickStore(k.Stores, value)
		if err != nil || got == nil || *got != want {
			t.Errorf("%s: got %+v, %v; want %+v", value, got, err, want)
		}
	}
	for stores, want := range map[int]string{
		2: `The company has no knowledge store whose id, slug or alias is "kayaks". It has 2 knowledge stores.`,
		1: `The company has no knowledge store whose id, slug or alias is "kayaks". It has 1 knowledge store.`,
		0: `The company has no knowledge store whose id, slug or alias is "kayaks". It has none.`,
	} {
		got, err := pickStore(k.Stores[:stores], "kayaks")
		if got != nil || err == nil || err.Error() != want {
			t.Errorf("%d stores: got %+v, %v; want %q", stores, got, err, want)
		}
	}
}

// Whatever Plexon lists, a turn offers the food lookup, the web pair with
// -web and the knowledge pair with -knowledge, and nothing else.
func TestTheToolsOfferedAreAFixedList(t *testing.T) {
	for name, tc := range map[string]struct {
		web   bool
		store *knowledgeStore
		want  []string
	}{
		"no flags":   {false, nil, []string{"plexon_nutrition"}},
		"web":        {true, nil, []string{"plexon_nutrition", readTool, searchTool}},
		"knowledge":  {false, kayaks, []string{plexon.KnowledgeReadTool, plexon.KnowledgeSearchTool, "plexon_nutrition"}},
		"both flags": {true, kayaks, []string{plexon.KnowledgeReadTool, plexon.KnowledgeSearchTool, "plexon_nutrition", readTool, searchTool}},
	} {
		t.Run(name, func(t *testing.T) {
			fs, shop := setupKnowledge(t, tc.web, tc.store, nil)
			fs.On("POST /api/v1/chat", fakeserver.Stream(`data:{"type":"content","content":"Hello."}`, `data:[DONE]`))
			newVisitor(t, shop).say("Hi")
			if got := toolNames(t, fs.Last()); !slices.Equal(got, tc.want) {
				t.Errorf("the call offered %v, want %v", got, tc.want)
			}
		})
	}
}

// The knowledge lines, written out as the role carries them for kayaks.
const (
	knowledgeLines = `Beside the shop facts you may also use the shop's stored documents, "Harbour Kayaks handbook". The shop facts come first.
Passages of the documents found for the customer's message come with it. For any question the shop facts do not answer, answer from those passages when they hold the answer; when they do not, search the documents with the plexon_knowledge_search tool before you answer or say you do not know. Write query as a standalone phrase in the language the documents are written in, and put other wordings in queries.
When a result is cut short or you need the text around it, read around it with the plexon_knowledge_read tool and the result's ref.
When an answer comes from the documents, say which document.`
	knowledgeEnd = `When the documents do not answer the question either, say so and suggest calling the shop.`

	// knowledgeRole is a turn with the food lookup and the knowledge pair.
	knowledgeRole = todaysRole + "\n" + knowledgeLines + "\n" + knowledgeEnd

	// knowledgeWebRole is a turn with all five tools.
	knowledgeWebRole = shopCommon + `
Answer questions about the shop from the shop facts first.
For a question about calories or nutrition, look the food up with the plexon_nutrition tool, and say that the figures are for a typical item, not the shop's own recipe.
When the customer sends a picture of food, name each food you can see in it with your estimate of its weight in grams, look those up with the plexon_nutrition tool, and say that weights read from a photo are estimates.
` + picture + `
` + knowledgeLines + `
When neither the shop facts nor the documents answer a question, say so, then search the web with the plexon_web_search tool. When the customer sends links, read them with the plexon_read_url tool, all of them in one call.
Say where each answer came from: the shop facts, or the page you found it on.`
)

// With -knowledge the role names the store by its name and widens "only the
// shop facts"; the last round sends it unchanged. Without the
// flag the role is the one it always was, though Plexon lists the knowledge
// tools.
func TestTheKnowledgeRole(t *testing.T) {
	for name, tc := range map[string]struct {
		web   bool
		store *knowledgeStore
		want  string
	}{
		"knowledge":         {false, kayaks, knowledgeRole},
		"knowledge and web": {true, kayaks, knowledgeWebRole},
		"no flags":          {false, nil, todaysRole},
		"web":               {true, nil, allToolsRole},
	} {
		t.Run(name, func(t *testing.T) {
			fs, shop := setupKnowledge(t, tc.web, tc.store, map[string]http.HandlerFunc{
				"plexon_nutrition": fakeserver.Error(429, "rate_limited", "Too many calls.", "Retry-After: 1"),
			})
			fs.On("POST /api/v1/chat", fakeserver.Stream(`data:{"type":"tool_call","tool_id":"call_1","name":"plexon_nutrition","args":"{}"}`, `data:[DONE]`))
			newVisitor(t, shop).say("Calories?")
			chats := chatRequests(fs)
			if len(chats) != maxToolRounds+1 {
				t.Fatalf("%d chat calls", len(chats))
			}
			if role := roleOf(t, chats[0]); role != tc.want {
				t.Errorf("the role:\n%s\nwant:\n%s", role, tc.want)
			}
			if role := roleOf(t, chats[maxToolRounds]); role != tc.want {
				t.Errorf("the last round's role:\n%s", role)
			}
			if tc.store == nil {
				for _, s := range []string{"knowledge", "documents", "Harbour"} {
					if strings.Contains(roleOf(t, chats[0]), s) {
						t.Errorf("a turn without -knowledge holds %q", s)
					}
				}
			}
		})
	}
}

// The store is fixed by the flag. Whatever stores the model names, the search
// Plexon receives names the one store, by its id.
func TestAKnowledgeSearchReadsOnlyTheFlagsStore(t *testing.T) {
	for name, args := range map[string]string{
		"another store": `{"query":"single kayak price","stores":["paddling-guides"]}`,
		"several":       `{"query":"single kayak price","stores":["paddling-guides","harbour-kayaks","handbook"]}`,
		"none":          `{"query":"single kayak price","queries":["kayak hire"]}`,
		// Valid JSON that does not fit the typed request: stores is
		// overwritten, so it is dropped before the decode.
		"a word for stores": `{"query":"single kayak price","stores":"handbook"}`,
		"stores as null":    `{"query":"single kayak price","stores":null}`,
	} {
		t.Run(name, func(t *testing.T) {
			fs, shop := setupKnowledge(t, false, kayaks, nil)
			fs.On("POST /api/v1/chat",
				fakeserver.Stream(toolCallFrame("call_1", plexon.KnowledgeSearchTool, args), `data:[DONE]`),
				fakeserver.Stream(`data:{"type":"content","content":"18 euros an hour."}`, `data:[DONE]`))
			newVisitor(t, shop).say("How much is a kayak?")
			calls := toolCalls(fs)
			if len(calls) != 1 || calls[0].Header.Get("Mcp-Name") != plexon.KnowledgeSearchTool {
				t.Fatalf("%d tool calls", len(calls))
			}
			got := toolArgs(t, calls[0])
			if fmt.Sprint(got["stores"]) != "["+kayaks.ID+"]" || got["query"] != "single kayak price" {
				t.Errorf("the search sent %v", got)
			}
		})
	}
}

// A read is fenced to the store too: a read with no ref is sent with the
// store's id, so it can never list the company's stores; a ref goes as the
// model wrote it. Each read gets a sentence that names the store.
func TestAKnowledgeReadIsFencedToTheFlagsStore(t *testing.T) {
	for name, tc := range map[string]struct {
		args string
		sent string
		step string
	}{
		"no arguments":    {``, `{"store":"` + kayaks.ID + `"}`, "Listing the documents in Harbour Kayaks handbook"},
		"empty":           {`{}`, `{"store":"` + kayaks.ID + `"}`, "Listing the documents in Harbour Kayaks handbook"},
		"another list":    {`{"store":"paddling-guides","page":2}`, `{"store":"` + kayaks.ID + `","page":2}`, "Listing the documents in Harbour Kayaks handbook"},
		"a document":      {`{"store":"paddling-guides","document":"rentals/price-list.md"}`, `{"store":"` + kayaks.ID + `","document":"rentals/price-list.md"}`, "Reading rentals/price-list.md in Harbour Kayaks handbook"},
		"a ref":           {`{"ref":"kp_kayak_single_hour","before":1,"after":3}`, `{"ref":"kp_kayak_single_hour","before":1,"after":3}`, "Reading more of Harbour Kayaks handbook"},
		"a document only": {`{"document":"rentals/price-list.md"}`, `{"store":"` + kayaks.ID + `","document":"rentals/price-list.md"}`, "Reading rentals/price-list.md in Harbour Kayaks handbook"},
		"a page only":     {`{"page":2}`, `{"store":"` + kayaks.ID + `","page":2}`, "Listing the documents in Harbour Kayaks handbook"},
		// A blank ref is no ref: the server trims it, and a read with no
		// arguments lists the company's stores.
		"a blank ref":           {`{"ref":" \t"}`, `{"store":"` + kayaks.ID + `"}`, "Listing the documents in Harbour Kayaks handbook"},
		"a blank ref and store": {`{"ref":"  ","store":"paddling-guides"}`, `{"store":"` + kayaks.ID + `"}`, "Listing the documents in Harbour Kayaks handbook"},
		"a store not a string":  {`{"store":5}`, `{"store":"` + kayaks.ID + `"}`, "Listing the documents in Harbour Kayaks handbook"},
		// A ref with a store goes as written: the server refuses the pair.
		"a ref and a store": {`{"ref":"kp_kayak_single_hour","store":"paddling-guides"}`, `{"ref":"kp_kayak_single_hour","store":"paddling-guides"}`, "Reading more of Harbour Kayaks handbook"},
	} {
		t.Run(name, func(t *testing.T) {
			fs, shop := setupKnowledge(t, false, kayaks, nil)
			fs.On("POST /api/v1/chat",
				fakeserver.Stream(toolCallFrame("call_1", plexon.KnowledgeReadTool, tc.args), `data:[DONE]`),
				fakeserver.Stream(`data:{"type":"content","content":"Here it is."}`, `data:[DONE]`))
			evs := newVisitor(t, shop).say("What is in there?")
			if len(evs) == 0 || evs[0].Type != "step" || evs[0].Text != tc.step {
				t.Errorf("events:\n%s\nwant first step:%s", trace(evs), tc.step)
			}
			calls := toolCalls(fs)
			if len(calls) != 1 {
				t.Fatalf("%d tool calls", len(calls))
			}
			var want map[string]any
			_ = json.Unmarshal([]byte(tc.sent), &want)
			if got := toolArgs(t, calls[0]); fmt.Sprint(got) != fmt.Sprint(want) {
				t.Errorf("the read sent %v, want %v", got, want)
			}
		})
	}
}

// A ref of another store of the company resolves on the server. Its answer
// reaches neither the model nor the page.
func TestARefIntoAnotherStoreReachesNeitherTheModelNorThePage(t *testing.T) {
	other := servedAnswer(t, map[string]any{
		"store": "paddling-guides", "document": "tides.md",
		"passages": []map[string]any{{"ref": "kp_tide_1", "path": []string{"tides"}, "text": "Low tide at the slipway is at noon."}},
		"metered":  map[string]any{"cost_microcredits": 100000},
	})
	fs, shop := setupKnowledge(t, false, kayaks, map[string]http.HandlerFunc{plexon.KnowledgeReadTool: fakeserver.JSON(200, other)})
	fs.On("POST /api/v1/chat",
		fakeserver.Stream(toolCallFrame("call_1", plexon.KnowledgeReadTool, `{"ref":"kp_tide_1"}`), `data:[DONE]`),
		fakeserver.Stream(`data:{"type":"content","content":"I cannot read that."}`, `data:[DONE]`))
	logged := captureLog(t)
	v := newVisitor(t, shop)
	evs := v.say("When is low tide?")
	if got, want := trace(evs), "step:Reading more of Harbour Kayaks handbook\ndelta\ndone"; got != want {
		t.Errorf("events:\n%s\nwant:\n%s", got, want)
	}
	// The dropped answer was served, so its fee is in the turn's cost.
	if done := evs[len(evs)-1]; done.Cost != 0.1 {
		t.Errorf("the turn cost %v, want the read's 0.1", done.Cost)
	}
	if got := toolMessage(t, fs); got != "That passage is not among the documents this help desk reads." {
		t.Errorf("the model read %q", got)
	}
	if h := v.history(); len(h) != 2 || len(h[1].Passages) != 0 {
		t.Errorf("history = %+v", h)
	}
	// One log line names both slugs, and no line of the answer's text.
	out := logged.String()
	if want := `knowledge read: dropped an answer that names the store "paddling-guides"; this help desk reads "harbour-kayaks" (restart it after changing the store's slug)`; !strings.Contains(out, want) {
		t.Errorf("the log:\n%s\nwant a line:\n%s", out, want)
	}
	if strings.Contains(out, "Low tide") || strings.Contains(out, "tides.md") {
		t.Errorf("the log holds the answer's text:\n%s", out)
	}
}

// A read answered with the company's stores (a read with no arguments, as
// the server reads a blank ref) is dropped too: an answer is passed on only
// when it names this help desk's store.
func TestAReadThatListsTheStoresReachesNeitherTheModelNorThePage(t *testing.T) {
	fs, shop := setupKnowledge(t, false, kayaks, map[string]http.HandlerFunc{
		plexon.KnowledgeReadTool: fakeserver.JSON(200, golden(t, "hosted_knowledge_read_stores_result.json")),
	})
	fs.On("POST /api/v1/chat",
		fakeserver.Stream(toolCallFrame("call_1", plexon.KnowledgeReadTool, `{"ref":" "}`), `data:[DONE]`),
		fakeserver.Stream(`data:{"type":"content","content":"I cannot list those."}`, `data:[DONE]`))
	logged := captureLog(t)
	v := newVisitor(t, shop)
	evs := v.say("Which stores do you have?")
	if got, want := trace(evs), "step:Listing the documents in Harbour Kayaks handbook\ndelta\ndone"; got != want {
		t.Errorf("events:\n%s\nwant:\n%s", got, want)
	}
	if done := evs[len(evs)-1]; done.Cost != 0.1 {
		t.Errorf("the turn cost %v, want the read's 0.1", done.Cost)
	}
	if got := toolMessage(t, fs); got != "That passage is not among the documents this help desk reads." {
		t.Errorf("the model read %q", got)
	}
	if h := v.history(); len(h) != 2 || len(h[1].Passages) != 0 || h[1].Store != "" {
		t.Errorf("history = %+v", h)
	}
	out := logged.String()
	if !strings.Contains(out, `dropped an answer that names the store ""`) || strings.Contains(out, "corner-bakery") || strings.Contains(out, "Corner Bakery") {
		t.Errorf("the log:\n%s", out)
	}
}

// A help desk whose own store had an empty slug would match the empty store
// of a read that lists the stores. The slug is never empty today, and the
// check says so on its own rather than lean on that.
func TestAStoreWithNoSlugPassesOnNoListOfTheStores(t *testing.T) {
	noSlug := &knowledgeStore{ID: kayaks.ID, Name: kayaks.Name}
	fs, shop := setupKnowledge(t, false, noSlug, map[string]http.HandlerFunc{
		plexon.KnowledgeReadTool: fakeserver.JSON(200, golden(t, "hosted_knowledge_read_stores_result.json")),
	})
	fs.On("POST /api/v1/chat",
		fakeserver.Stream(toolCallFrame("call_1", plexon.KnowledgeReadTool, `{"ref":" "}`), `data:[DONE]`),
		fakeserver.Stream(`data:{"type":"content","content":"I cannot list those."}`, `data:[DONE]`))
	captureLog(t)
	v := newVisitor(t, shop)
	evs := v.say("Which stores do you have?")
	if got := toolMessage(t, fs); got != msgNotOurStore {
		t.Errorf("the model read %q", got)
	}
	if slices.ContainsFunc(evs, func(ev event) bool { return ev.Type == "passages" }) {
		t.Errorf("events:\n%s", trace(evs))
	}
	if h := v.history(); len(h) != 2 || len(h[1].Passages) != 0 || h[1].Store != "" {
		t.Errorf("history = %+v", h)
	}
}

// Without -knowledge the knowledge tools are never offered, though Plexon
// lists them, and a call of one the model makes anyway never reaches Plexon.
func TestWithoutTheKnowledgeFlagNoKnowledgeCallIsRun(t *testing.T) {
	for _, tc := range []struct{ tool, args string }{
		{plexon.KnowledgeSearchTool, `{"query":"kayak","stores":["paddling-guides"]}`},
		{plexon.KnowledgeReadTool, `{}`},
	} {
		t.Run(tc.tool, func(t *testing.T) {
			fs, shop := setupKnowledge(t, false, nil, nil)
			fs.On("POST /api/v1/chat",
				fakeserver.Stream(toolCallFrame("call_1", tc.tool, tc.args), `data:[DONE]`),
				fakeserver.Stream(`data:{"type":"content","content":"Sorry."}`, `data:[DONE]`))
			evs := newVisitor(t, shop).say("Which stores do you have?")
			if n := len(toolCalls(fs)); n != 0 {
				t.Errorf("%d tool calls went to Plexon", n)
			}
			if got := toolMessage(t, fs); got != "The tool is not available right now." {
				t.Errorf("the model read %q", got)
			}
			if slices.ContainsFunc(evs, func(ev event) bool { return ev.Type == "passages" || ev.Type == "step" }) {
				t.Errorf("events:\n%s", trace(evs))
			}
		})
	}
}

// Search in one call sends no tools, so on a -knowledge server that message
// does not read the documents either.
func TestAOneCallTurnOnAKnowledgeServerReadsNoDocuments(t *testing.T) {
	fs, shop := setupKnowledge(t, true, kayaks, nil)
	fs.On("POST /api/v1/chat", fakeserver.Stream(`data:{"type":"content","content":"Hello."}`, `data:[DONE]`))
	newVisitor(t, shop).sayWith(map[string]any{"message": "Hi", "web": oneCall})
	chats := chatRequests(fs)
	if len(chats) != 1 {
		t.Fatalf("%d chat calls", len(chats))
	}
	if names := toolNames(t, chats[0]); len(names) != 0 {
		t.Errorf("the one-call turn offered %v", names)
	}
	if role := roleOf(t, chats[0]); strings.Contains(role, "documents") || strings.Contains(role, "knowledge") {
		t.Errorf("the one-call turn's role names the documents:\n%s", role)
	}
	if n := len(toolCalls(fs)); n != 0 {
		t.Errorf("%d tool calls went to Plexon", n)
	}
}

// findStore lists the company's stores once and keeps the one the value
// names; a value that names none, and a list that fails, stop the program
// with one sentence.
func TestFindStoreReadsTheCompanysStores(t *testing.T) {
	list := golden(t, "knowledge_stores_list.json")
	for name, tc := range map[string]struct {
		answer http.HandlerFunc
		value  string
		want   *knowledgeStore
		err    string
	}{
		"by alias":    {fakeserver.JSON(200, list), "handbook", &knowledgeStore{ID: "6f1c2a8e-3b4d-4e5f-8a9b-0c1d2e3f4a5b", Slug: "kayak-club-handbook", Name: "Kayak Club Handbook"}, ""},
		"not found":   {fakeserver.JSON(200, list), "kayaks", nil, `The company has no knowledge store whose id, slug or alias is "kayaks". It has 2 knowledge stores.`},
		"failed read": {fakeserver.Error(401, "invalid_api_key", "The key is not valid."), "handbook", nil, "The company's knowledge stores could not be read: "},
	} {
		t.Run(name, func(t *testing.T) {
			fs := fakeserver.New(t)
			fs.On("GET /auth/company/payg/knowledge/stores", tc.answer)
			got, err := findStore(plexon.New(testKey, plexon.WithBaseURL(fs.URL)), tc.value)
			switch {
			case tc.want != nil && (err != nil || got == nil || *got != *tc.want):
				t.Errorf("got %+v, %v; want %+v", got, err, tc.want)
			case tc.want == nil && (got != nil || err == nil || !strings.HasPrefix(err.Error(), tc.err)):
				t.Errorf("got %+v, %v; want the sentence %q", got, err, tc.err)
			}
			if n := len(fs.Requests()); n != 1 {
				t.Errorf("%d requests, want the one list", n)
			}
		})
	}
}

// The usage text that -h prints never holds the company key or the store
// from the environment; the environment fills a flag left empty.
func TestTheUsageTextHoldsNoKeyFromTheEnvironment(t *testing.T) {
	t.Setenv("PLEXON_COMPANY_KEY", testKey)
	t.Setenv("PLEXON_KNOWLEDGE_STORE", "staff-rotas")
	fl := flag.NewFlagSet("company-chat", flag.ContinueOnError)
	var usage bytes.Buffer
	fl.SetOutput(&usage)
	opts := defineFlags(fl)
	fl.PrintDefaults()
	if s := usage.String(); strings.Contains(s, testKey) || strings.Contains(s, "staff-rotas") {
		t.Errorf("the usage text holds the environment's values:\n%s", s)
	} else if !strings.Contains(s, "(default $PLEXON_COMPANY_KEY)") || !strings.Contains(s, "$PLEXON_KNOWLEDGE_STORE") {
		t.Errorf("the usage text does not name the variables:\n%s", s)
	}
	if err := fl.Parse(nil); err != nil {
		t.Fatal(err)
	}
	opts.fromEnv()
	if *opts.key != testKey || *opts.knowledge != "staff-rotas" {
		t.Errorf("an empty flag reads the environment: key %q, knowledge %q", *opts.key, *opts.knowledge)
	}

	fl = flag.NewFlagSet("company-chat", flag.ContinueOnError)
	opts = defineFlags(fl)
	if err := fl.Parse([]string{"-key", "plx_c_from_the_flag", "-knowledge", "handbook"}); err != nil {
		t.Fatal(err)
	}
	opts.fromEnv()
	if *opts.key != "plx_c_from_the_flag" || *opts.knowledge != "handbook" {
		t.Errorf("the flag wins: key %q, knowledge %q", *opts.key, *opts.knowledge)
	}
}

// lockedBuffer is a log output the handler's goroutine writes and the test
// reads.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// captureLog sends the standard log to a buffer for the rest of the test.
func captureLog(t *testing.T) *lockedBuffer {
	t.Helper()
	b := &lockedBuffer{}
	prev := log.Writer()
	log.SetOutput(b)
	t.Cleanup(func() { log.SetOutput(prev) })
	return b
}

// The sentences the model reads for arguments that are JSON but do not fit
// the tool.
const (
	searchArgs = "The arguments did not fit the tool. plexon_knowledge_search takes query (a string), queries (a list of strings), stores (a list of strings) and max_results (a whole number)."
	readArgs   = "The arguments did not fit the tool. plexon_knowledge_read takes ref, store and document (strings), and before, after, page and max_chars (whole numbers)."
)

// What the model reads for each kind of answer: a refusal's own sentence, the
// loop's sentence for arguments that do not decode, the server's sentence for
// an empty query (sent nowhere), and the loop's sentence for a failure.
func TestTheModelReadsASentenceForEachKnowledgeFailure(t *testing.T) {
	const stale = "This ref no longer resolves. Its document was changed or removed, or the ref was not copied whole. Search again and use a ref from the new results."
	for name, tc := range map[string]struct {
		tool, args string
		answer     http.HandlerFunc
		want       string
		sent       bool
	}{
		"refusal":       {plexon.KnowledgeReadTool, `{"ref":"kp_gone"}`, fakeserver.JSON(200, refusal(stale)), stale, true},
		"empty refusal": {plexon.KnowledgeReadTool, `{"ref":"kp_gone"}`, fakeserver.JSON(200, refusal("")), "The tool is not available right now.", true},
		"bad args":      {plexon.KnowledgeSearchTool, `{"query":5}`, nil, searchArgs, false},
		"a word count":  {plexon.KnowledgeSearchTool, `{"query":"kayak","max_results":"5"}`, nil, searchArgs, false},
		"not an object": {plexon.KnowledgeSearchTool, `["kayak"]`, nil, searchArgs, false},
		"not json":      {plexon.KnowledgeSearchTool, `{"query":`, nil, "The arguments of that call were not valid JSON.", false},
		"empty query":   {plexon.KnowledgeSearchTool, `{"query":"  "}`, nil, "query is empty. Send what to look for, in the language the documents are written in.", false},
		"busy":          {plexon.KnowledgeSearchTool, `{"query":"kayak"}`, fakeserver.Error(429, "credits_in_use", "Every credit of the pool is held."), "The tool is not available right now.", true},
		"bad read arg":  {plexon.KnowledgeReadTool, `{"page":"two"}`, nil, readArgs, false},
		"bad ref":       {plexon.KnowledgeReadTool, `{"ref":7}`, nil, readArgs, false},
		"read not json": {plexon.KnowledgeReadTool, `{"ref":"kp`, nil, "The arguments of that call were not valid JSON.", false},
	} {
		t.Run(name, func(t *testing.T) {
			var calls map[string]http.HandlerFunc
			if tc.answer != nil {
				calls = map[string]http.HandlerFunc{tc.tool: tc.answer}
			}
			fs, shop := setupKnowledge(t, false, kayaks, calls)
			fs.On("POST /api/v1/chat",
				fakeserver.Stream(toolCallFrame("call_1", tc.tool, tc.args), `data:[DONE]`),
				fakeserver.Stream(`data:{"type":"content","content":"Sorry."}`, `data:[DONE]`))
			evs := newVisitor(t, shop).say("How much?")
			if last := evs[len(evs)-1]; last.Type != "done" {
				t.Errorf("events:\n%s", trace(evs))
			}
			if got := toolMessage(t, fs); got != tc.want {
				t.Errorf("the model read %q, want %q", got, tc.want)
			}
			if n := len(toolCalls(fs)); (n == 1) != tc.sent {
				t.Errorf("%d tool calls went to Plexon", n)
			}
			if slices.ContainsFunc(evs, func(ev event) bool { return ev.Type == "passages" }) {
				t.Errorf("passages reached the page: %s", trace(evs))
			}
		})
	}
}

// A served search reaches the model as the typed result without its fee, and
// the turn's cost on the page is the model calls and the lookups together.
func TestAServedSearchReachesTheModelWithoutItsFee(t *testing.T) {
	fs, shop := setupKnowledge(t, false, kayaks, nil)
	fs.On("POST /api/v1/chat",
		fakeserver.Stream(toolCallFrame("call_1", plexon.KnowledgeSearchTool, `{"query":"single kayak price"}`),
			`data:{"type":"metered","metered":{"cost":0,"cost_microcredits":100000,"rate_card":"peak","purchased":0}}`, `data:[DONE]`),
		fakeserver.Stream(`data:{"type":"content","content":"18 euros an hour."}`,
			`data:{"type":"metered","metered":{"cost":0,"cost_microcredits":50000,"rate_card":"peak","purchased":0}}`, `data:[DONE]`))
	evs := newVisitor(t, shop).say("How much is a kayak?")
	if done := evs[len(evs)-1]; done.Type != "done" || done.Cost != 0.25 {
		t.Errorf("the turn's cost must add the model calls and the search: %+v", done)
	}
	msg := toolMessage(t, fs)
	if strings.Contains(msg, "metered") || strings.Contains(msg, "cost_microcredits") {
		t.Errorf("the model read the fee: %s", msg)
	}
	var res plexon.KnowledgeSearchResult
	if err := json.Unmarshal([]byte(msg), &res); err != nil || len(res.Results) != 2 || res.Results[0].Ref != "kp_kayak_single_hour" {
		t.Errorf("the model read %s (%v)", msg, err)
	}
}

// The model reads a page as the .NET example writes it: the " > " the server
// joins a path with stays as it is, not >, and no newline is added.
func TestAReadPageReachesTheModelAsWritten(t *testing.T) {
	fs, shop := setupKnowledge(t, false, kayaks, map[string]http.HandlerFunc{
		plexon.KnowledgeReadTool: fakeserver.JSON(200, golden(t, "hosted_knowledge_read_page_result.json")),
	})
	fs.On("POST /api/v1/chat",
		fakeserver.Stream(toolCallFrame("call_1", plexon.KnowledgeReadTool, `{}`), `data:[DONE]`),
		fakeserver.Stream(`data:{"type":"content","content":"Here."}`, `data:[DONE]`))
	newVisitor(t, shop).say("What do you have?")
	msg := toolMessage(t, fs)
	const start = `{"store":"harbour-kayaks","document":"rentals/price-list.md","pages":1,"page":1,"text":"price-list > Prices\n`
	if !strings.HasPrefix(msg, start) || strings.HasSuffix(msg, "\n") {
		t.Errorf("the model read:\n%s\nwant it to start:\n%s", msg, start)
	}
}

// A searched turn: a step before each call, the passages each served call
// found after it, each passage once, and a reload shows the same list.
func TestKnowledgeStepsAndPassagesReachThePageInOrder(t *testing.T) {
	long := strings.Repeat("Paddle on the left of the channel. ", 30)
	search := servedAnswer(t, map[string]any{
		"query": "single kayak price",
		"results": []map[string]any{
			{"ref": "kp_kayak_single_hour", "store": "harbour-kayaks", "document": "rentals/price-list.md", "path": []string{"price-list", "Prices", "Single kayak"}, "key": "Single kayak", "text": "A single kayak rents for 18 euros an hour.", "score": 0.8, "match": []string{"kayak"}},
			{"ref": "kp_rules_channel", "store": "harbour-kayaks", "document": "rules.md", "path": []string{"rules", "On the water"}, "text": long, "score": 0.3, "match": []string{"kayak"}, "truncated": true},
		},
		"metered": map[string]any{"cost_microcredits": 100000},
	})
	fs, shop := setupKnowledge(t, false, kayaks, map[string]http.HandlerFunc{plexon.KnowledgeSearchTool: fakeserver.JSON(200, search)})
	fs.On("POST /api/v1/chat",
		fakeserver.Stream(`data:{"type":"content","content":"Let me look."}`, toolCallFrame("call_1", plexon.KnowledgeSearchTool, `{"query":"single   kayak\nprice"}`), `data:[DONE]`),
		fakeserver.Stream(toolCallFrame("call_2", plexon.KnowledgeReadTool, `{"ref":"kp_kayak_single_hour"}`), `data:[DONE]`),
		fakeserver.Stream(`data:{"type":"content","content":"18 euros an hour, from rentals/price-list.md."}`, `data:[DONE]`))
	v := newVisitor(t, shop)
	evs := v.say("How much is a single kayak?")
	want := `delta
step:Searching Harbour Kayaks handbook for "single kayak price"
passages:Harbour Kayaks handbook:2
step:Reading more of Harbour Kayaks handbook
passages:Harbour Kayaks handbook:2
delta
delta
done`
	if got := trace(evs); got != want {
		t.Fatalf("events:\n%s\nwant:\n%s", got, want)
	}
	first := evs[2].Passages
	if p := first[0]; p.Document != "rentals/price-list.md" || strings.Join(p.Path, " > ") != "price-list > Prices > Single kayak" || p.Key != "Single kayak" || p.Text != "A single kayak rents for 18 euros an hour." {
		t.Errorf("the first passage = %+v", p)
	}
	if got := first[1].Text; got != clip(long, 600) || utf8.RuneCountInString(got) != 603 {
		t.Errorf("a long passage reached the page with %d characters", utf8.RuneCountInString(got))
	}
	// The read's three passages hold the one the search found: it is not
	// listed twice.
	var texts []string
	for _, p := range evs[4].Passages {
		texts = append(texts, p.Text)
	}
	if !slices.Equal(texts, []string{"Prices are per boat and include the kit.", "A double kayak rents for 28 euros an hour."}) {
		t.Errorf("the read listed %q", texts)
	}

	h := v.history()
	if len(h) != 2 {
		t.Fatalf("history = %+v", h)
	}
	if h[1].Store != kayaks.Name || len(h[1].Passages) != 4 || fmt.Sprint(h[1].Passages) != fmt.Sprint(append(slices.Clone(first), evs[4].Passages...)) {
		t.Errorf("a reload lists %q %+v", h[1].Store, h[1].Passages)
	}
}

// A reset and a failed turn leave no passages behind.
func TestAResetAndAFailedTurnLeaveNoPassagesBehind(t *testing.T) {
	fs, shop := setupKnowledge(t, false, kayaks, nil)
	fs.On("POST /api/v1/chat",
		fakeserver.Stream(toolCallFrame("call_1", plexon.KnowledgeSearchTool, `{"query":"kayak"}`), `data:[DONE]`),
		fakeserver.Stream(`data:{"type":"content","content":"18 euros."}`, `data:[DONE]`),
		fakeserver.Stream(toolCallFrame("call_2", plexon.KnowledgeSearchTool, `{"query":"kayak"}`), `data:[DONE]`),
		fakeserver.Error(402, "credits_exhausted", "Your credits and the company pool cannot pay for this call."),
		fakeserver.Stream(`data:{"type":"content","content":"Hello."}`, `data:[DONE]`))
	v := newVisitor(t, shop)
	v.say("How much is a kayak?")
	if h := v.history(); len(h) != 2 || len(h[1].Passages) != 2 {
		t.Fatalf("the turn left no passages to clear: %+v", h)
	}
	res, err := v.hc.Post(shop+"/api/reset", "application/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()

	if evs := v.say("And a double?"); evs[len(evs)-1].Type != "error" {
		t.Fatalf("events:\n%s", trace(evs))
	}
	v.say("Hi")
	h := v.history()
	if len(h) != 2 || h[1].Text != "Hello." || !h[1].empty() {
		t.Errorf("history = %+v", h)
	}
}

// A stopped turn keeps the passages the visitor saw, as it keeps web results.
func TestAStoppedTurnKeepsItsPassages(t *testing.T) {
	fs, shop := setupKnowledge(t, false, kayaks, nil)
	fs.On("POST /api/v1/chat",
		fakeserver.Stream(toolCallFrame("call_1", plexon.KnowledgeSearchTool, `{"query":"kayak"}`), `data:[DONE]`),
		fakeserver.StreamWith(func(r *http.Request) { <-r.Context().Done() }, contentFrame("A single kayak is 18 euros.")),
		fakeserver.Stream(`data:{"type":"content","content":"You are welcome."}`, `data:[DONE]`))
	v := newVisitor(t, shop)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	body, _ := json.Marshal(map[string]any{"message": "How much is a kayak?"})
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, shop+"/api/chat", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	res, err := v.hc.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	sc := bufio.NewScanner(res.Body)
	for sc.Scan() {
		if data, ok := strings.CutPrefix(sc.Text(), "data: "); ok {
			var ev event
			_ = json.Unmarshal([]byte(data), &ev)
			if ev.Type == "delta" {
				cancel() // the customer presses stop
				break
			}
		}
	}
	res.Body.Close()

	v.sayWhenFree(map[string]any{"message": "Thanks"})
	h := v.history()
	if len(h) != 4 || h[1].Text != "A single kayak is 18 euros." || len(h[1].Passages) != 2 || h[1].Store != kayaks.Name {
		t.Errorf("history = %+v", h)
	}
}

func TestTheConfigNamesTheKnowledgeStoreOnlyWithTheFlag(t *testing.T) {
	_, off := setupKnowledge(t, false, nil, nil)
	_, on := setupKnowledge(t, true, kayaks, nil)
	if got, ok := config(t, off)["knowledge"]; ok {
		t.Errorf("without -knowledge the config says knowledge = %v", got)
	}
	got := config(t, on)
	if got["knowledge"] != kayaks.Name || got["web"] != true {
		t.Errorf("with -knowledge and -web the config says %v", got)
	}
}

// The page reads the event and the config member the server sends, and builds
// the list of passages with DOM calls.
func TestThePageReadsThePassages(t *testing.T) {
	b, err := staticFiles.ReadFile("static/app.js")
	if err != nil {
		t.Fatal(err)
	}
	page := string(b)
	for _, s := range []string{"'passages'", "body.knowledge", "view.passages", "addPassages"} {
		if !strings.Contains(page, s) {
			t.Errorf("the page does not hold %q", s)
		}
	}
	// The passages are the company's documents, text a tool passed on: they
	// go into the page through DOM calls and textContent, never as HTML.
	_, body, ok := strings.Cut(page, "\nfunction addPassages(")
	if ok {
		body, _, ok = strings.Cut(body, "\n}\n")
	}
	if !ok {
		t.Fatal("app.js holds no function addPassages")
	}
	for _, s := range []string{"innerHTML", "insertAdjacentHTML", "outerHTML"} {
		if strings.Contains(body, s) {
			t.Errorf("addPassages uses %s", s)
		}
	}
	if !strings.Contains(body, "textContent") {
		t.Error("addPassages sets no textContent")
	}
	html, err := staticFiles.ReadFile("static/index.html")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(html), `id="dev-store"`) {
		t.Error(`index.html holds no dev-store row`)
	}
}

// --- The knowledge field beside the tools -------------------------------------

// knowledgeFrame is the knowledge event of a chat stream that found the
// passages given, or served false with reason when reason is not "".
func knowledgeFrame(t *testing.T, reason string, passages ...plexon.KnowledgeUsagePassage) string {
	t.Helper()
	k := plexon.KnowledgeUsage{Served: reason == "", Passages: passages, Reason: plexon.KnowledgeReason(reason)}
	if k.Passages == nil {
		k.Passages = []plexon.KnowledgeUsagePassage{}
	}
	for _, p := range passages {
		k.Chars += p.Chars
	}
	b, err := json.Marshal(map[string]any{"type": "knowledge", "knowledge": k})
	if err != nil {
		t.Fatal(err)
	}
	return "data:" + string(b)
}

var priceList = plexon.KnowledgeUsagePassage{Ref: "kp_kayak_single_hour", Store: "harbour-kayaks", Document: "rentals/price-list.md", Path: []string{"Prices", "Single kayak"}, Chars: 44}
var rulesPassage = plexon.KnowledgeUsagePassage{Ref: "kp_rules_channel", Store: "harbour-kayaks", Document: "rules.md", Path: []string{"On the water"}, Chars: 120}

// knowledgeAskOf answers the knowledge member of a chat call, nil when the
// call carried none.
func knowledgeAskOf(t *testing.T, r fakeserver.Request) any {
	t.Helper()
	return r.JSON(t)["knowledge"]
}

// With -knowledge every call of a turn carries the field with the one store's
// id, the question call, each tool round and the last round, beside the two
// knowledge tools. Without the flag no call carries it, and neither does a
// one-call web turn on a -knowledge server (Plexon refuses the field beside
// web tools).
func TestEveryCallOfAKnowledgeTurnCarriesTheField(t *testing.T) {
	for name, tc := range map[string]struct {
		web   bool
		store *knowledgeStore
	}{
		"knowledge":         {false, kayaks},
		"knowledge and web": {true, kayaks},
		"no flags":          {false, nil},
		"web":               {true, nil},
	} {
		t.Run(name, func(t *testing.T) {
			fs, shop := setupKnowledge(t, tc.web, tc.store, map[string]http.HandlerFunc{
				"plexon_nutrition": fakeserver.Error(429, "rate_limited", "Too many calls.", "Retry-After: 1"),
			})
			fs.On("POST /api/v1/chat", fakeserver.Stream(`data:{"type":"tool_call","tool_id":"call_1","name":"plexon_nutrition","args":"{}"}`, `data:[DONE]`))
			newVisitor(t, shop).say("Calories?")
			chats := chatRequests(fs)
			if len(chats) != maxToolRounds+1 {
				t.Fatalf("%d chat calls", len(chats))
			}
			for i, c := range chats {
				got := knowledgeAskOf(t, c)
				if tc.store == nil {
					if got != nil {
						t.Errorf("call %d carried knowledge %v without -knowledge", i, got)
					}
					continue
				}
				if fmt.Sprint(got) != "map[stores:["+kayaks.ID+"]]" {
					t.Errorf("call %d carried knowledge %v", i, got)
				}
				if !slices.Contains(toolNames(t, c), plexon.KnowledgeSearchTool) {
					t.Errorf("call %d carried the field without the knowledge tools: %v", i, toolNames(t, c))
				}
			}
		})
	}

	fs, shop := setupKnowledge(t, true, kayaks, nil)
	fs.On("POST /api/v1/chat", fakeserver.Stream(`data:{"type":"content","content":"Hello."}`, `data:[DONE]`))
	newVisitor(t, shop).sayWith(map[string]any{"message": "Hi", "web": map[string]bool{"one_call": true}})
	chats := chatRequests(fs)
	if len(chats) != 1 || chats[0].JSON(t)["web_tools"] == nil {
		t.Fatalf("the one-call turn made %d calls", len(chats))
	}
	if got := knowledgeAskOf(t, chats[0]); got != nil {
		t.Errorf("a one-call web turn carried knowledge %v", got)
	}
}

// A picture sent with no words has nothing to search for, so no call of its
// turn asks for knowledge, the tool rounds and the last round included.
func TestAPictureAloneAsksForNoKnowledge(t *testing.T) {
	fs, shop := setupKnowledge(t, false, kayaks, map[string]http.HandlerFunc{
		"plexon_nutrition": fakeserver.Error(429, "rate_limited", "Too many calls.", "Retry-After: 1"),
	})
	fs.On("POST /api/v1/chat", fakeserver.Stream(`data:{"type":"tool_call","tool_id":"call_1","name":"plexon_nutrition","args":"{}"}`, `data:[DONE]`))
	newVisitor(t, shop).sayWith(map[string]any{"message": "", "images": []string{tinyPNG}})
	chats := chatRequests(fs)
	if len(chats) != maxToolRounds+1 {
		t.Fatalf("%d chat calls", len(chats))
	}
	for i, c := range chats {
		if got := knowledgeAskOf(t, c); got != nil {
			t.Errorf("call %d of a picture alone carried knowledge %v", i, got)
		}
	}
}

// What the field did shows as one step before the answer, as a tool call
// does: the passages read, nothing found, or a store that could not be
// searched. The turn's cost is the metered frames, which hold the fee.
func TestTheFieldsLineReachesThePage(t *testing.T) {
	for name, tc := range map[string]struct {
		frame string
		want  string
	}{
		"served":      {knowledgeFrame(t, "", priceList, rulesPassage), "step:Read 2 passages from Harbour Kayaks handbook\n"},
		"one":         {knowledgeFrame(t, "", priceList), "step:Read 1 passage from Harbour Kayaks handbook\n"},
		"nothing":     {knowledgeFrame(t, ""), "step:Found no passage in Harbour Kayaks handbook for the question\n"},
		"not served":  {knowledgeFrame(t, "busy"), "step:Harbour Kayaks handbook could not be searched\n"},
		"unavailable": {knowledgeFrame(t, string(plexon.KnowledgeUnavailable)), "step:Harbour Kayaks handbook could not be searched\n"},
		// A reason Plexon adds later still reads as a store that failed.
		"a new reason": {knowledgeFrame(t, "some_new_reason"), "step:Harbour Kayaks handbook could not be searched\n"},
		// Nothing to search for is not a store that failed: no line.
		"no query": {knowledgeFrame(t, string(plexon.KnowledgeReasonNoQuery)), ""},
	} {
		t.Run(name, func(t *testing.T) {
			fs, shop := setupKnowledge(t, false, kayaks, nil)
			fs.On("POST /api/v1/chat", fakeserver.Stream(tc.frame, `data:{"type":"content","content":"18 euros an hour."}`,
				`data:{"type":"metered","metered":{"cost":0,"cost_microcredits":150000,"rate_card":"peak","purchased":0}}`, `data:[DONE]`))
			evs := newVisitor(t, shop).say("How much is a kayak?")
			want := tc.want + "delta\ndone"
			if got := trace(evs); got != want {
				t.Errorf("events:\n%s\nwant:\n%s", got, want)
			}
			if done := evs[len(evs)-1]; done.Cost != 0.15 {
				t.Errorf("the turn's cost = %v, want the metered 0.15", done.Cost)
			}
		})
	}
}

// A turn whose first call answers from the passages makes one model call and
// runs no tool. A turn that searches again gets the line once: the tool round
// reads the same passages again, for free, and says nothing new.
func TestAnAnswerFromThePassagesMakesOneModelCall(t *testing.T) {
	fs, shop := setupKnowledge(t, false, kayaks, nil)
	fs.On("POST /api/v1/chat", fakeserver.Stream(knowledgeFrame(t, "", priceList), `data:{"type":"content","content":"18 euros an hour, from rentals/price-list.md."}`, `data:[DONE]`))
	v := newVisitor(t, shop)
	v.say("How much is a single kayak?")
	if n, calls := len(chatRequests(fs)), len(toolCalls(fs)); n != 1 || calls != 0 {
		t.Errorf("%d model calls and %d tool calls, want 1 and 0", n, calls)
	}
	if h := v.history(); len(h) != 2 || h[1].Text != "18 euros an hour, from rentals/price-list.md." {
		t.Errorf("history = %+v", h)
	}

	fs, shop = setupKnowledge(t, false, kayaks, nil)
	fs.On("POST /api/v1/chat",
		fakeserver.Stream(knowledgeFrame(t, ""), toolCallFrame("call_1", plexon.KnowledgeSearchTool, `{"query":"single kayak price"}`), `data:[DONE]`),
		fakeserver.Stream(knowledgeFrame(t, ""), `data:{"type":"content","content":"18 euros an hour."}`, `data:[DONE]`))
	evs := newVisitor(t, shop).say("What does one boat cost?")
	want := `step:Found no passage in Harbour Kayaks handbook for the question
step:Searching Harbour Kayaks handbook for "single kayak price"
passages:Harbour Kayaks handbook:2
delta
done`
	if got := trace(evs); got != want {
		t.Errorf("events:\n%s\nwant:\n%s", got, want)
	}
}
