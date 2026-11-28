package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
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
