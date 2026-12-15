package plexon_test

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/hellenic-development/plexon-go"
)

// The live tests call a real server and spend real credits. They are skipped
// unless PLEXON_BASE_URL and PLEXON_COMPANY_KEY are set.
//
//	PLEXON_LIVE_MEDIA=1  also makes one picture, one clip and one song
//	PLEXON_LIVE_WEB=1    also runs four web tool turns (a search, a read, one without, one refused),
//	                     and one call of each hosted web tool (0.24 credits for the two)
//	PLEXON_LIVE_MONEY=1  also moves one dollar to the pool and one to an account, and changes
//	                     the desktop access settings and puts each back as it found it
//	PLEXON_LIVE_GROUP    a user group's id or slug, to send as X-Plexon-Group; with
//	                     PLEXON_LIVE_MONEY its desktop amount is changed and put back too
//	PLEXON_LIVE_STRUCTURED=1  also runs one turn with a response_format and one with
//	                     tool_choice none (a server that does not serve them fails both),
//	                     and one report turn with a larger schema that logs whether the
//	                     answer matched and, when it did not, sends one repair request
//	                     (one or two charged calls; it never fails on a mismatch),
//	                     and one repair request: an answer to schema A checked against
//	                     schema B, which adds a required member, then the repair request
//	                     sent (two charged calls when the first answer matches A; a
//	                     second answer that misses B is logged, not failed)
//	PLEXON_LIVE_KNOWLEDGE=1  also makes one knowledge store of its own, uploads to it (free),
//	                     makes six served calls of the two knowledge tools (0.6 credits),
//	                     one chat call with knowledge naming that store (the model's
//	                     cost plus 0.1 credit) and deletes the store; it never touches a
//	                     store it did not make
//	PLEXON_LIVE_HANDLE   the account the knowledge tool calls are made for, plexon-go-live
//	                     when unset (one fixed handle, so only the first run makes an account)

func liveClient(t *testing.T) *plexon.Client {
	t.Helper()
	base, key := os.Getenv("PLEXON_BASE_URL"), os.Getenv("PLEXON_COMPANY_KEY")
	if base == "" || key == "" {
		t.Skip("set PLEXON_BASE_URL and PLEXON_COMPANY_KEY to run the live tests")
	}
	return plexon.New(key, plexon.WithBaseURL(base), plexon.WithUserAgent("plexon-go-live-test"))
}

// liveHandle is one account for the whole run, so the run makes one account.
var liveHandle = fmt.Sprintf("plexon-go-live-%d", time.Now().Unix())

func liveAccount(t *testing.T) (*plexon.Client, *plexon.Account) {
	c := liveClient(t)
	var opts []plexon.AccountOption
	if g := os.Getenv("PLEXON_LIVE_GROUP"); g != "" {
		opts = append(opts, plexon.WithGroup(g))
	}
	return c, c.Account(liveHandle, append(opts, plexon.WithCustomer("live+test"))...)
}

func liveCtx(t *testing.T, d time.Duration) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), d)
	t.Cleanup(cancel)
	return ctx
}

var bakery = plexon.ChatRequest{
	Persona:      "You are the help desk of Acme Bakery. Answer in one short sentence.",
	Instructions: "Acme Bakery opens at 7:00, Monday to Saturday.",
	SmallPrompt:  true,
}

func TestLive01UnknownHandleIsNotCreatedByARead(t *testing.T) {
	c := liveClient(t)
	_, err := c.Account(liveHandle + "-never").Balance(liveCtx(t, time.Minute))
	if !errors.Is(err, plexon.ErrAccountNotFound) {
		t.Fatalf("err = %v, want account_not_found", err)
	}
}

func TestLive02ChatTwoTurns(t *testing.T) {
	_, acct := liveAccount(t)
	ctx := liveCtx(t, 3*time.Minute)
	var conv plexon.Conversation

	conv.Add(plexon.UserText("When do you open? Answer with the time only."))
	req := bakery
	req.Messages = conv.Messages()
	first, err := acct.Chat(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("turn 1: %q usage=%+v metered=%+v marketplaces=%v", first.Response, first.Usage, first.Metered, first.Marketplaces)
	if !strings.Contains(first.Response, "7") || strings.Contains(first.Response, "<final>") {
		t.Errorf("reply = %q", first.Response)
	}
	if first.Metered == nil || first.Metered.CostMicrocredits <= 0 || first.Usage == nil || first.Usage.TotalTokens == 0 {
		t.Errorf("no charge or usage on the answer: %+v %+v", first.Metered, first.Usage)
	}
	conv.Add(first.Message())

	conv.Add(plexon.UserText("Repeat the time you just told me, digits only."))
	req.Messages = conv.Messages()
	stream, err := acct.ChatStream(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	pieces := 0
	for ev, err := range stream.All() {
		if err != nil {
			t.Fatal(err)
		}
		if ev.Type == plexon.ChatContent {
			pieces++
		}
	}
	second := stream.Response()
	t.Logf("turn 2: %q in %d pieces, usage=%+v metered=%+v", second.Response, pieces, second.Usage, second.Metered)
	if pieces == 0 || !strings.Contains(second.Response, "7") {
		t.Errorf("the streamed reply did not use the history: %q", second.Response)
	}
	if second.Metered == nil || second.Usage == nil {
		t.Errorf("no charge or usage on the stream: %+v %+v", second.Metered, second.Usage)
	}
}

func TestLive03BalanceAndVoices(t *testing.T) {
	_, acct := liveAccount(t)
	ctx := liveCtx(t, time.Minute)
	bal, err := acct.Balance(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("balance: %+v", bal)
	if bal.Plan != "payg" || bal.Available.Credits <= 0 {
		t.Errorf("balance = %+v", bal)
	}
	voices, err := acct.Voices(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(voices) == 0 {
		t.Error("no voices")
	}
}

func TestLive04OwnToolRoundTrip(t *testing.T) {
	_, acct := liveAccount(t)
	ctx := liveCtx(t, 3*time.Minute)
	tool := plexon.Tool{
		Name:        "get_weather",
		Description: "The current weather in a city.",
		InputSchema: map[string]any{"type": "object", "properties": map[string]any{"city": map[string]any{"type": "string"}}, "required": []string{"city"}},
	}
	var conv plexon.Conversation
	conv.Add(plexon.UserText("What is the weather in Athens right now?"))
	req := plexon.ChatRequest{Messages: conv.Messages(), Tools: []plexon.Tool{tool}, ToolChoice: plexon.ToolChoiceRequired, SmallPrompt: true}

	stream, err := acct.ChatStream(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	first, err := stream.Collect()
	if err != nil {
		t.Fatal(err)
	}
	if len(first.ToolCalls) == 0 {
		t.Fatalf("the model called no tool: %+v", first)
	}
	call := first.ToolCalls[0]
	var args struct{ City string }
	if err := call.DecodeArguments(&args); err != nil || !strings.Contains(strings.ToLower(args.City), "athens") {
		t.Fatalf("arguments = %q (%v)", call.Function.Arguments, err)
	}
	conv.Add(first.Message(), plexon.ToolResult(call, `{"temperature_c": 18, "sky": "clear"}`))

	req.Messages, req.ToolChoice = conv.Messages(), ""
	second, err := acct.Chat(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("after the tool: %q", second.Response)
	if !strings.Contains(second.Response, "18") {
		t.Errorf("the reply did not use the tool's result: %q", second.Response)
	}
}

func TestLive05HostedTools(t *testing.T) {
	_, acct := liveAccount(t)
	ctx := liveCtx(t, 2*time.Minute)
	tools, err := acct.HostedTools(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(tools) == 0 {
		t.Skip("the server offers no hosted tools")
	}
	for _, tl := range tools {
		t.Logf("hosted tool %s", tl.Name)
	}
	_, err = acct.CallHostedTool(ctx, "no_such_tool_"+liveHandle, nil)
	var pe *plexon.Error
	if !errors.As(err, &pe) || pe.RPCCode == 0 {
		t.Errorf("an unknown tool: %#v", err)
	}
}

func TestLive06SpeechThenTranscribe(t *testing.T) {
	_, acct := liveAccount(t)
	ctx := liveCtx(t, 4*time.Minute)
	sp, err := acct.Speak(ctx, plexon.SpeechRequest{Text: "Your order has shipped. It should arrive on Thursday."})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("speech: %d bytes of %s, voice %s, %d characters, metered=%+v", len(sp.Audio), sp.Format, sp.Voice, sp.Characters, sp.Metered)
	if len(sp.Audio) < 1000 || sp.Format != "mp3" || sp.Metered == nil {
		t.Fatalf("speech = %+v", sp)
	}

	stream, err := acct.SpeakStream(ctx, plexon.SpeechRequest{Text: "Thank you.", Format: "pcm"})
	if err != nil {
		t.Fatal(err)
	}
	var pcm int
	var usage *plexon.SpeechUsage
	for ev, err := range stream.All() {
		if err != nil {
			t.Fatal(err)
		}
		if ev.Audio != nil {
			if len(ev.Audio.Data)%2 != 0 {
				t.Errorf("slice %d holds half a sample", ev.Audio.Seq)
			}
			pcm += len(ev.Audio.Data)
		}
		if ev.Usage != nil {
			usage = ev.Usage
		}
	}
	if pcm == 0 || usage == nil {
		t.Errorf("streamed speech: %d bytes, usage %+v", pcm, usage)
	}

	tr, err := acct.Transcribe(ctx, plexon.TranscribeRequest{File: bytes.NewReader(sp.Audio), Filename: "order.mp3", Language: "en"})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("transcript: %q, %v, metered=%+v", tr.Text, tr.Duration, tr.Metered)
	if !strings.Contains(strings.ToLower(tr.Text), "thursday") || tr.Duration <= 0 {
		t.Errorf("transcript = %+v", tr)
	}
}

func TestLive07CompanyAndHistories(t *testing.T) {
	c, _ := liveAccount(t)
	ctx := liveCtx(t, 2*time.Minute)
	co, err := c.Company(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("company: reserve %.2f, pool %.2f, users %v, auto top up %+v", co.Balance.USD, co.Pool.USD, co.Users, co.AutoTopUp)
	if co.CompanyID == "" || co.Enabled == nil || !*co.Enabled || co.CreditsPerUSD != 100 {
		t.Errorf("company = %+v", co)
	}

	info, err := c.FindAccount(ctx, liveHandle)
	if err != nil {
		t.Fatalf("the account the chat created was not found: %v", err)
	}
	if info.Handle != liveHandle || info.ID == "" {
		t.Errorf("account = %+v", info)
	}

	debits := 0
	for m, err := range c.AccountHistory(ctx, info.ID, plexon.HistoryQuery{Limit: 2}) {
		if err != nil {
			t.Fatal(err)
		}
		if m.Kind == "debit" {
			debits++
			if m.Customer != "live+test" {
				t.Errorf("the customer id was not recorded: %+v", m)
			}
		}
	}
	if debits < 2 {
		t.Errorf("%d debits in the history of an account that made several calls", debits)
	}

	n := 0
	for e, err := range c.PoolUsage(ctx, plexon.PoolUsageQuery{HistoryQuery: plexon.HistoryQuery{Customer: "live+test", From: time.Now().Add(-time.Hour)}}) {
		if err != nil {
			t.Fatal(err)
		}
		if e.Customer != "live+test" {
			t.Errorf("pool usage entry = %+v", e)
		}
		n++
	}
	t.Logf("%d pool usage rows for this customer id", n)

	entries, err := c.LedgerPage(ctx, 5, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		t.Logf("ledger %d %s %.2f by %s %q", e.ID, e.Kind, e.Amount.USD, e.Actor, e.Note)
	}

	seen := false
	for u, err := range c.Accounts(ctx, plexon.AccountsQuery{Search: "plexon-go-live", Limit: 2}) {
		if err != nil {
			t.Fatal(err)
		}
		seen = seen || u.Handle == liveHandle
	}
	if !seen {
		t.Error("the listing did not hold the live account")
	}
}

func TestLive08Money(t *testing.T) {
	if os.Getenv("PLEXON_LIVE_MONEY") == "" {
		t.Skip("set PLEXON_LIVE_MONEY=1 to move money")
	}
	c, _ := liveAccount(t)
	ctx := liveCtx(t, 2*time.Minute)
	before, err := c.Company(ctx)
	if err != nil {
		t.Fatal(err)
	}
	key := "plexon-go-live-pool-" + liveHandle
	first, err := c.TopUpPool(ctx, plexon.Dollars(1), plexon.WithNote("plexon-go live test"), plexon.WithIdempotencyKey(key))
	if err != nil {
		t.Fatal(err)
	}
	if first.Replayed || first.Pool.Microcredits != before.Pool.Microcredits+1e8 && first.Pool.Credits < before.Pool.Credits+99 {
		t.Errorf("pool before %+v after %+v", before.Pool, first.Pool)
	}
	again, err := c.TopUpPool(ctx, plexon.Dollars(1), plexon.WithNote("plexon-go live test"), plexon.WithIdempotencyKey(key))
	if err != nil || !again.Replayed {
		t.Errorf("the same key moved money twice or failed: %+v %v", again, err)
	}
	if _, err := c.TopUpPool(ctx, plexon.Dollars(2), plexon.WithIdempotencyKey(key)); !errors.Is(err, plexon.ErrIdempotencyReused) {
		t.Errorf("a reused key for another move: %v", err)
	}

	info, err := c.FindAccount(ctx, liveHandle)
	if err != nil {
		t.Fatal(err)
	}
	top, err := c.TopUpAccount(ctx, info.ID, plexon.Cents(100), plexon.WithNote("plexon-go live test"))
	if err != nil {
		t.Fatal(err)
	}
	if top.Balance == nil || top.Balance.Credits < 99 {
		t.Errorf("top up = %+v", top)
	}

	issued, err := c.CreateUserKey(ctx, info.ID, "plexon-go live test")
	if err != nil {
		t.Fatal(err)
	}
	user := plexon.New(issued.Token, plexon.WithBaseURL(os.Getenv("PLEXON_BASE_URL")))
	rows, _, err := user.Self().HistoryPage(ctx, plexon.HistoryQuery{Limit: 5})
	if err != nil || len(rows) == 0 {
		t.Errorf("the account's own ledger: %d rows, %v", len(rows), err)
	}
	bal, err := user.Self().Balance(ctx)
	if err != nil || bal.Purchased.Credits < 99 {
		t.Errorf("the account's own balance: %+v %v", bal, err)
	}
	if err := c.RevokeUserKey(ctx, info.ID, issued.ID); err != nil {
		t.Fatal(err)
	}
	keys, err := c.UserKeys(ctx, info.ID)
	if err != nil || len(keys) == 0 || keys[0].RevokedAt == nil {
		t.Errorf("keys after the revoke: %+v %v", keys, err)
	}
	if _, err := c.TopUpPool(ctx, plexon.Dollars(10_000_000)); err == nil {
		t.Error("a move above the limit went through")
	}
}

func TestLive09Media(t *testing.T) {
	if os.Getenv("PLEXON_LIVE_MEDIA") == "" {
		t.Skip("set PLEXON_LIVE_MEDIA=1 to make a picture, a clip and a song")
	}
	_, acct := liveAccount(t)

	t.Run("image", func(t *testing.T) {
		ctx := liveCtx(t, 5*time.Minute)
		img, err := acct.Image(ctx, plexon.ImageRequest{Prompt: "A loaf of sourdough on a wooden table, watercolour", AspectRatio: "1:1"})
		if err != nil {
			t.Fatal(err)
		}
		var buf bytes.Buffer
		n, err := plexon.Download(ctx, img.URL, &buf)
		t.Logf("image: %s, %d bytes, metered=%+v", img.Size, n, img.Metered)
		if err != nil || n < 1000 || img.Metered == nil {
			t.Errorf("download: %d bytes, %v", n, err)
		}
	})
	t.Run("music", func(t *testing.T) {
		ctx := liveCtx(t, 10*time.Minute)
		song, err := acct.Music(ctx, plexon.MusicRequest{Style: "A short, calm piano jingle for a bakery", Instrumental: true, Audio: &plexon.AudioOptions{Format: "wav"}})
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("song: %d bytes, %v, metered=%+v", len(song.Audio), song.Duration, song.Metered)
		if len(song.Audio) != song.SizeBytes || string(song.Audio[:4]) != "RIFF" {
			t.Errorf("song audio: %d bytes, size_bytes %d", len(song.Audio), song.SizeBytes)
		}
	})
	t.Run("video", func(t *testing.T) {
		ctx := liveCtx(t, 15*time.Minute)
		stream, err := acct.VideoStream(ctx, plexon.VideoRequest{Prompt: "Steam rising from a fresh loaf of bread", Duration: 4})
		if err != nil {
			t.Fatal(err)
		}
		var done *plexon.Video
		progress := 0
		for ev, err := range stream.All() {
			if err != nil {
				t.Fatal(err)
			}
			if ev.Progress != nil {
				progress++
			}
			if ev.Done != nil {
				done = ev.Done
			}
		}
		if done == nil || done.URL == "" || progress == 0 {
			t.Fatalf("clip = %+v after %d progress events", done, progress)
		}
		t.Logf("clip: %s metered=%+v", done.URL[:40], done.Metered)
	})
}

func TestLive10WebTools(t *testing.T) {
	if os.Getenv("PLEXON_LIVE_WEB") == "" {
		t.Skip("set PLEXON_LIVE_WEB=1 to run the web tool turns")
	}
	_, acct := liveAccount(t)
	const question = "What is the latest stable release of Go, and when was it released? Name your source."

	t.Run("search", func(t *testing.T) {
		// The model decides whether to search (7 times in 8 for this kind
		// of question in one measurement), so a turn that did not search is
		// asked once more before it counts as a failure.
		for attempt := 1; ; attempt++ {
			ctx := liveCtx(t, 3*time.Minute)
			stream, err := acct.ChatStream(ctx, plexon.ChatRequest{
				Messages:    []plexon.Message{plexon.UserText(question)},
				WebTools:    &plexon.WebTools{Search: true},
				SmallPrompt: true,
			})
			if err != nil {
				t.Fatal(err)
			}
			steps := 0
			for ev, err := range stream.All() {
				if err != nil {
					t.Fatal(err)
				}
				if ev.Type == plexon.ChatWebTool {
					steps++
					t.Logf("step: %s %s %q %s", ev.WebTool.Tool, ev.WebTool.Action, ev.WebTool.Query, ev.WebTool.URL)
				}
			}
			resp := stream.Response()
			t.Logf("search, attempt %d: %q, %d sources, %d citations, web=%+v usage=%+v metered=%+v", attempt, resp.Response, len(resp.Sources), len(resp.Citations), resp.Web, resp.Usage, resp.Metered)
			if resp.Response == "" {
				t.Error("no reply")
			}
			if resp.Metered == nil || resp.Metered.CostMicrocredits <= 0 || resp.Usage == nil || resp.Usage.TotalTokens == 0 {
				t.Errorf("no charge or usage: %+v %+v", resp.Metered, resp.Usage)
			}
			if resp.Web == nil || !resp.Web.Served {
				t.Fatalf("web = %+v, want served", resp.Web)
			}
			if resp.Web.Searches == 0 {
				if attempt == 1 {
					t.Log("the model answered without a search: asking once more")
					continue
				}
				t.Fatalf("two answers in a row made no search: web = %+v", resp.Web)
			}
			if steps == 0 || len(resp.Sources) == 0 {
				t.Errorf("a search ran with %d web steps and %d sources", steps, len(resp.Sources))
			}
			t.Logf("%d citations", len(resp.Citations))
			return
		}
	})
	t.Run("read", func(t *testing.T) {
		ctx := liveCtx(t, 3*time.Minute)
		resp, err := acct.Chat(ctx, plexon.ChatRequest{
			Messages:    []plexon.Message{plexon.UserText("What is the main heading of the page at https://example.com? Answer with the heading only.")},
			WebTools:    &plexon.WebTools{ReadURLs: true},
			SmallPrompt: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("read: %q, sources=%+v web=%+v", resp.Response, resp.Sources, resp.Web)
		if !strings.Contains(strings.ToLower(resp.Response), "example domain") {
			t.Errorf("reply = %q", resp.Response)
		}
		if resp.Web == nil || resp.Web.Pages < 1 {
			t.Errorf("web = %+v", resp.Web)
		}
	})
	t.Run("without", func(t *testing.T) {
		ctx := liveCtx(t, 3*time.Minute)
		resp, err := acct.Chat(ctx, plexon.ChatRequest{Messages: []plexon.Message{plexon.UserText(question)}, SmallPrompt: true})
		if err != nil {
			t.Fatal(err)
		}
		if resp.Web != nil || len(resp.Sources) != 0 {
			t.Errorf("a turn that did not ask: web %+v, %d sources", resp.Web, len(resp.Sources))
		}
	})
	t.Run("deep without search", func(t *testing.T) {
		ctx := liveCtx(t, time.Minute)
		_, err := acct.Chat(ctx, plexon.ChatRequest{
			Messages:    []plexon.Message{plexon.UserText(question)},
			WebTools:    &plexon.WebTools{Deep: true},
			SmallPrompt: true,
		})
		var pe *plexon.Error
		if !errors.As(err, &pe) || pe.Status != 400 || pe.Key != plexon.KeyValidationError {
			t.Fatalf("err = %#v, want a 400 %s", err, plexon.KeyValidationError)
		}
		t.Logf("refused: %s (%s)", pe.Message, pe.Key)
	})
}

func TestLive11HostedWebTools(t *testing.T) {
	if os.Getenv("PLEXON_LIVE_WEB") == "" {
		t.Skip("set PLEXON_LIVE_WEB=1 to call the hosted web tools")
	}
	_, acct := liveAccount(t)

	tools, err := acct.HostedTools(liveCtx(t, time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tl := range tools {
		names = append(names, tl.Name)
	}
	t.Logf("hosted tools: %v", names)
	for _, want := range []string{"plexon_nutrition", "plexon_read_url", "plexon_web_search"} {
		if !slices.Contains(names, want) {
			t.Errorf("the list has no %s", want)
		}
	}

	t.Run("search", func(t *testing.T) {
		out, err := acct.CallHostedTool(liveCtx(t, time.Minute), "plexon_web_search", map[string]any{"query": "Go release history", "count": 3})
		if err != nil {
			t.Fatal(err)
		}
		var got struct {
			Query   string `json:"query"`
			Results []struct {
				URL string `json:"url"`
			} `json:"results"`
		}
		if err := json.Unmarshal(out.StructuredContent, &got); err != nil {
			t.Fatalf("structured content: %v (%d bytes of text)", err, len(out.Text()))
		}
		urls := make([]string, 0, len(got.Results))
		for _, r := range got.Results {
			urls = append(urls, r.URL)
		}
		t.Logf("search %q: isError %v, %d results %v", got.Query, out.IsError, len(got.Results), urls)
		if out.IsError || len(got.Results) == 0 || len(got.Results) > 3 {
			t.Errorf("a search for %q answered %d results (isError %v)", got.Query, len(got.Results), out.IsError)
		}
	})
	t.Run("read", func(t *testing.T) {
		// A page not read before can take up to 30 seconds.
		out, err := acct.CallHostedTool(liveCtx(t, 2*time.Minute), "plexon_read_url", map[string]any{"urls": []string{"https://go.dev/doc/devel/release"}, "max_chars": 2000})
		if err != nil {
			t.Fatal(err)
		}
		var got struct {
			Pages []struct {
				URL        string `json:"url"`
				Title      string `json:"title"`
				Text       string `json:"text"`
				Error      string `json:"error"`
				Truncated  bool   `json:"truncated"`
				TotalChars int    `json:"total_chars"`
			} `json:"pages"`
		}
		if err := json.Unmarshal(out.StructuredContent, &got); err != nil {
			t.Fatalf("structured content: %v (%d bytes of text)", err, len(out.Text()))
		}
		if out.IsError || len(got.Pages) != 1 {
			t.Fatalf("isError %v, %d pages", out.IsError, len(got.Pages))
		}
		p := got.Pages[0]
		t.Logf("read %s: title %q, %d characters of %d, truncated %v, error %q", p.URL, p.Title, len(p.Text), p.TotalChars, p.Truncated, p.Error)
		if p.Text == "" || !p.Truncated || p.Error != "" {
			t.Errorf("the page came back with %d characters, truncated %v, error %q", len(p.Text), p.Truncated, p.Error)
		}
	})
}

// liveUSD answers the dollars an amount was set with, and false when its
// microcredits are not a whole number of cents (it could not be put back
// exactly).
func liveUSD(a *plexon.Amount, ucPerCent int64) (plexon.USD, bool) {
	if a == nil {
		return 0, true
	}
	if ucPerCent <= 0 || a.Microcredits%ucPerCent != 0 {
		return 0, false
	}
	return plexon.Cents(a.Microcredits / ucPerCent), true
}

func sameAmount(a, b *plexon.Amount) bool {
	return a == nil && b == nil || a != nil && b != nil && a.Microcredits == b.Microcredits
}

// desktopAsFound answers the changes that name the switch, the share and the
// company's own amount as before holds them.
func desktopAsFound(before *plexon.DesktopAccess, share, member plexon.USD) []plexon.DesktopChange {
	changes := []plexon.DesktopChange{plexon.WithDesktopEnabled(before.Enabled), plexon.WithMonthlyShare(share), plexon.WithMemberAmount(member)}
	if before.MonthlyShare == nil {
		changes[1] = plexon.WithoutMonthlyShare()
	}
	if before.MemberAmount == nil {
		changes[2] = plexon.WithoutMemberAmount()
	}
	return changes
}

// sameDesktop reports whether a holds the switch and the two amounts of b.
func sameDesktop(a, b *plexon.DesktopAccess) bool {
	return a.Enabled == b.Enabled && sameAmount(a.MonthlyShare, b.MonthlyShare) && sameAmount(a.MemberAmount, b.MemberAmount)
}

// liveTry runs do up to three times and answers the last error.
func liveTry(do func() error) error {
	var err error
	for range 3 {
		if err = do(); err == nil {
			return nil
		}
	}
	return err
}

// TestLive12DesktopAccess reads every desktop access route. It changes the
// settings only when the company's switch is off: then it changes every
// setting and puts each back as it found it, in a cleanup that also runs when
// the test fails. When the switch is on it skips the write half, because a
// reply already in flight for one of the company's people would be charged
// to their own credits while the switch is off, and other server instances
// keep the cached "off" for up to 30 seconds after the restore. It then
// sends one change that names the values the server already holds (the
// server answers the view and writes nothing, unless a setting changed
// between this test's read and that write) and keeps every read, both
// pool usage filters, the members page, the unknown group and the refused
// amount. A run that is interrupted puts nothing back: with the switch off
// it can leave the amounts emptied or set to the test's own figures, never
// the switch on without a share of 0.
func TestLive12DesktopAccess(t *testing.T) {
	if os.Getenv("PLEXON_LIVE_MONEY") == "" {
		t.Skip("set PLEXON_LIVE_MONEY=1 to change the desktop access settings")
	}
	c := liveClient(t)
	ctx := liveCtx(t, 2*time.Minute)
	co, err := c.Company(ctx)
	if err != nil {
		t.Fatal(err)
	}
	before, err := c.DesktopAccess(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("desktop access before: on %v, share %+v, member amount %+v, %d groups", before.Enabled, before.MonthlyShare, before.MemberAmount, len(before.Groups))
	ucPerCent := co.CreditsPerUSD * 10_000
	share, okShare := liveUSD(before.MonthlyShare, ucPerCent)
	member, okMember := liveUSD(before.MemberAmount, ucPerCent)
	if !okShare || !okMember {
		t.Fatalf("an amount is not a whole number of cents and could not be put back: %+v %+v", before.MonthlyShare, before.MemberAmount)
	}
	var group *plexon.DesktopGroup
	var groupAmount plexon.USD
	if g := os.Getenv("PLEXON_LIVE_GROUP"); g != "" {
		for i := range before.Groups {
			if before.Groups[i].GroupID == g || before.Groups[i].Slug == g {
				group = &before.Groups[i]
			}
		}
		if group == nil {
			t.Fatalf("PLEXON_LIVE_GROUP %q is none of the company's groups", g)
		}
		var ok bool
		if groupAmount, ok = liveUSD(group.Amount, ucPerCent); !ok {
			t.Fatalf("the group's amount is not a whole number of cents: %+v", group.Amount)
		}
	}

	if before.Enabled {
		t.Log("the company's switch is on: the write half is skipped (a reply in flight would be charged to a person's own credits, and other server instances would keep a cached off); one change names the values the server already holds")
		same, err := c.SetDesktopAccess(ctx, desktopAsFound(before, share, member)...)
		if err != nil {
			t.Fatal(err)
		}
		if !sameDesktop(same, before) {
			t.Errorf("a change that names the values held moved them: on %v share %+v member amount %+v", same.Enabled, same.MonthlyShare, same.MemberAmount)
		}
	} else {
		// A timeout of the test binary (10 minutes by default for all the live
		// tests together) ends the process without running any cleanup, so
		// the settings would stay changed. Four minutes cover this test's
		// context and the cleanup's.
		if d, ok := t.Deadline(); ok && time.Until(d) < 4*time.Minute {
			t.Skip("less than four minutes are left before the test binary times out, and a timeout runs no cleanup: run with -timeout 30m")
		}
		t.Cleanup(func() {
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			if group != nil {
				err := liveTry(func() error {
					var g *plexon.DesktopGroup
					var err error
					if group.Amount == nil {
						g, err = c.ClearGroupAmount(ctx, group.GroupID)
					} else {
						g, err = c.SetGroupAmount(ctx, group.GroupID, groupAmount)
					}
					if err == nil && !sameAmount(g.Amount, group.Amount) {
						err = fmt.Errorf("the group's amount reads %+v", g.Amount)
					}
					return err
				})
				if err != nil {
					t.Errorf("LEFT BEHIND: group %s amount, want %+v (%v)", group.GroupID, group.Amount, err)
				}
			}
			if err := liveTry(func() error {
				after, err := c.SetDesktopAccess(ctx, desktopAsFound(before, share, member)...)
				if err == nil && !sameDesktop(after, before) {
					err = fmt.Errorf("desktop access reads on %v share %+v member amount %+v", after.Enabled, after.MonthlyShare, after.MemberAmount)
				}
				return err
			}); err != nil {
				t.Errorf("LEFT BEHIND: desktop access, want on %v share %+v member amount %+v (%v)", before.Enabled, before.MonthlyShare, before.MemberAmount, err)
			}
		})

		// The switch off, the share at 0, the company amount at 1.23 dollars.
		// What follows turns the switch on, which is safe only with this
		// answer seen: a failure here ends the test.
		off, err := c.SetDesktopAccess(ctx, plexon.WithDesktopEnabled(false), plexon.WithMonthlyShare(plexon.Cents(0)), plexon.WithMemberAmount(plexon.Cents(123)))
		if err != nil {
			t.Fatal(err)
		}
		if off.Enabled || off.MonthlyShare == nil || off.MonthlyShare.Microcredits != 0 || off.MemberAmount == nil || off.MemberAmount.Microcredits != 123*ucPerCent {
			t.Fatalf("after the first change: %+v share %+v member %+v", off, off.MonthlyShare, off.MemberAmount)
		}
		// The switch on alone: the share of 0 still lets nobody draw, and the
		// amounts are not changed.
		on, err := c.SetDesktopAccess(ctx, plexon.WithDesktopEnabled(true))
		if err != nil {
			t.Fatal(err)
		}
		if !on.Enabled || !sameAmount(on.MonthlyShare, off.MonthlyShare) || !sameAmount(on.MemberAmount, off.MemberAmount) {
			t.Errorf("turning the switch on changed more: %+v", on)
		}
		// Off again, with both amounts emptied.
		if _, err := c.SetDesktopAccess(ctx, plexon.WithDesktopEnabled(false), plexon.WithoutMonthlyShare(), plexon.WithoutMemberAmount()); err != nil {
			t.Fatal(err)
		}
		read, err := c.DesktopAccess(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if read.Enabled || read.MonthlyShare != nil || read.MemberAmount != nil || read.ShareLeft != nil {
			t.Errorf("read back: %+v share %+v member %+v share left %+v", read, read.MonthlyShare, read.MemberAmount, read.ShareLeft)
		}
		if group != nil {
			g, err := c.SetGroupAmount(ctx, group.GroupID, plexon.Cents(456))
			if err != nil || g.Amount == nil || g.Amount.Microcredits != 456*ucPerCent {
				t.Errorf("group amount set: %+v (%v)", g, err)
			}
			if g, err = c.ClearGroupAmount(ctx, group.GroupID); err != nil || g.Amount != nil {
				t.Errorf("group amount emptied: %+v (%v)", g, err)
			}
		}
	}

	// The server checks every field before it writes any, so a refused
	// amount changes nothing, with the switch on or off.
	var pe *plexon.Error
	if _, err := c.SetDesktopAccess(ctx, plexon.WithMonthlyShare(plexon.Dollars(1_000_001))); !errors.As(err, &pe) || pe.Key != plexon.KeyInvalidAmount {
		t.Errorf("a share above the ceiling: %v", err)
	}
	if _, err := c.SetGroupAmount(ctx, "00000000-0000-4000-8000-000000000000", plexon.Dollars(1)); !errors.Is(err, plexon.ErrGroupNotFound) {
		t.Errorf("a group nobody has: %v", err)
	}

	members, total, err := c.DesktopMembersPage(ctx, plexon.DesktopMembersQuery{Limit: 5})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%d of %d members", len(members), total)
	if total < len(members) {
		t.Errorf("total %d under the page's %d", total, len(members))
	}
	for _, m := range members {
		if !before.Enabled && m.Left.Microcredits != 0 {
			t.Errorf("with the switch off %s may still draw %+v", m.UserID, m.Left)
		}
	}

	for use, want := range map[plexon.PoolUse]bool{plexon.PoolUseDesktop: true, plexon.PoolUseSoftware: false} {
		rows, _, err := c.PoolUsagePage(ctx, plexon.PoolUsageQuery{HistoryQuery: plexon.HistoryQuery{Limit: 20}, Use: use})
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("%d pool usage rows for %s", len(rows), use)
		for _, r := range rows {
			if r.Desktop != want {
				t.Errorf("a %s row: %+v", use, r)
			}
		}
	}
	if _, _, err := c.PoolUsagePage(ctx, plexon.PoolUsageQuery{HistoryQuery: plexon.HistoryQuery{Limit: 1}}); err != nil {
		t.Fatal(err)
	}
}

// The structured tests need a server that serves response_format and
// tool_choice none, so they have their own switch.
func liveStructured(t *testing.T) *plexon.Account {
	t.Helper()
	if os.Getenv("PLEXON_LIVE_STRUCTURED") == "" {
		t.Skip("set PLEXON_LIVE_STRUCTURED=1 to run the response_format and tool_choice none turns")
	}
	_, acct := liveAccount(t)
	return acct
}

func TestLive13ResponseFormat(t *testing.T) {
	acct := liveStructured(t)
	ctx := liveCtx(t, 3*time.Minute)
	schema := map[string]any{
		"type":                 "object",
		"properties":           map[string]any{"opens": map[string]any{"type": "string"}, "days": map[string]any{"type": "integer"}},
		"required":             []string{"opens", "days"},
		"additionalProperties": false,
	}
	req := bakery
	req.Messages = []plexon.Message{plexon.UserText("When do you open, and how many days a week?")}
	req.ResponseFormat = plexon.JSONSchema("opening_hours", schema)

	stream, err := acct.ChatStream(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	// Collect checks the document against the schema.
	resp, err := stream.Collect()
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("answer: %q metered=%+v", resp.Response, resp.Metered)
	var doc struct {
		Opens *string `json:"opens"`
		Days  *int    `json:"days"`
	}
	if err := resp.Decode(&doc); err != nil {
		t.Fatalf("the answer does not decode: %v\n%s", err, resp.Response)
	}
	if doc.Opens == nil {
		t.Errorf("the document has no opens: %s", resp.Response)
	}
	if doc.Days == nil {
		t.Errorf("the document has no days: %s", resp.Response)
	}
	if resp.Metered == nil {
		t.Error("no charge on the answer")
	}
}

// TestLive15StructuredReport asks for a schema with many required members,
// an enum and a nested list, which a model may miss on the first try. It
// only reports: a model's miss is not a defect of the library. On a
// mismatch it sends the repair request once and reports the second answer.
// It fails only on a transport or server error, or a missing response.
func TestLive15StructuredReport(t *testing.T) {
	acct := liveStructured(t)
	ctx := liveCtx(t, 5*time.Minute)
	str := map[string]any{"type": "string"}
	integer := map[string]any{"type": "integer"}
	line := map[string]any{
		"type":                 "object",
		"properties":           map[string]any{"sku": str, "name": str, "qty": map[string]any{"type": "integer", "minimum": 1}, "unit_price": map[string]any{"type": "number", "minimum": 0}},
		"required":             []string{"sku", "name", "qty", "unit_price"},
		"additionalProperties": false,
	}
	schema := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"order_id":    str,
			"customer":    str,
			"status":      map[string]any{"type": "string", "enum": []string{"received", "baking", "ready", "collected", "cancelled"}},
			"pickup_date": map[string]any{"type": "string", "minLength": 10, "maxLength": 10},
			"pickup_hour": map[string]any{"type": "integer", "minimum": 7, "maximum": 19},
			"paid":        map[string]any{"type": "boolean"},
			"total":       map[string]any{"type": "number", "minimum": 0},
			"currency":    map[string]any{"type": "string", "const": "EUR"},
			"items_count": integer,
			"notes":       map[string]any{"type": []string{"string", "null"}},
			"allergens":   map[string]any{"type": "array", "items": str},
			"lines":       map[string]any{"type": "array", "items": line, "minItems": 1},
		},
		"required":             []string{"order_id", "customer", "status", "pickup_date", "pickup_hour", "paid", "total", "currency", "items_count", "notes", "allergens", "lines"},
		"additionalProperties": false,
	}
	req := bakery
	req.Persona = "You are the order desk of Acme Bakery."
	req.Messages = []plexon.Message{plexon.UserText("Order 4821 for Maria: two sourdough loaves at 4.50 each and a dozen almond croissants at 1.80 each, to collect on 2026-12-05 at 9. Not paid yet. She is allergic to sesame. Summarise the order.")}
	req.ResponseFormat = plexon.JSONSchema("bakery_order", schema)

	resp, err := acct.Chat(ctx, req)
	var se *plexon.SchemaError
	if err != nil && !errors.As(err, &se) {
		t.Fatal(err)
	}
	if resp == nil {
		t.Fatal("no response")
	}
	t.Logf("first answer matched: %v, charge %.6f credits", se == nil, resp.Metered.Credits())
	if se == nil {
		return
	}
	for _, p := range se.Problems {
		t.Logf("problem: %s", p)
	}
	t.Logf("first answer: %q", resp.Response)

	again, err := acct.Chat(ctx, se.RepairRequest(req))
	var se2 *plexon.SchemaError
	if err != nil && !errors.As(err, &se2) {
		t.Fatal(err)
	}
	if again == nil {
		t.Fatal("no response to the repair request")
	}
	t.Logf("repaired answer matched: %v, charge %.6f credits", se2 == nil, again.Metered.Credits())
	if se2 != nil {
		for _, p := range se2.Problems {
			t.Logf("problem after repair: %s", p)
		}
	}
}

// TestLive16RepairRequest proves the repair request against a real server
// without tricking the model: an answer that matches schema A is checked
// against schema B, which adds one required member, and the repair request
// built from that mismatch is sent. It only reports whether the second
// answer matches B. It fails on a transport or server error, or when the
// library does not call the first answer a mismatch of B.
func TestLive16RepairRequest(t *testing.T) {
	acct := liveStructured(t)
	ctx := liveCtx(t, 5*time.Minute)
	str := map[string]any{"type": "string"}
	props := map[string]any{"product": str, "flavour": str, "price": map[string]any{"type": "number", "minimum": 0}}
	schemaA := map[string]any{
		"type":                 "object",
		"properties":           props,
		"required":             []string{"product", "flavour", "price"},
		"additionalProperties": false,
	}
	propsB := maps.Clone(props)
	propsB["confidence"] = map[string]any{"type": "integer", "minimum": 0, "maximum": 100}
	schemaB := map[string]any{
		"type":                 "object",
		"properties":           propsB,
		"required":             []string{"product", "flavour", "price", "confidence"},
		"additionalProperties": false,
	}
	req := bakery
	req.Messages = []plexon.Message{plexon.UserText("Which cake do you recommend today, and what does it cost?")}
	req.ResponseFormat = plexon.JSONSchema("cake_pick", schemaA)

	resp, err := acct.Chat(ctx, req)
	if err != nil {
		var se *plexon.SchemaError
		if errors.As(err, &se) {
			t.Logf("the first answer does not match A, so there is nothing to prove: %v (charge %.6f credits)", err, se.Response.Metered.Credits())
			return
		}
		t.Fatal(err)
	}
	t.Logf("first answer, matches A: %q, charge %.6f credits", resp.Response, resp.Metered.Credits())

	formatB := plexon.JSONSchema("cake_pick", schemaB)
	err = resp.CheckFormat(formatB)
	var se *plexon.SchemaError
	if !errors.As(err, &se) {
		t.Fatalf("CheckFormat against B = %v, want a *SchemaError: the answer has no confidence", err)
	}
	for _, p := range se.Problems {
		t.Logf("problem against B: %s", p)
	}

	reqB := req
	reqB.ResponseFormat = formatB
	repair := se.RepairRequest(reqB)
	t.Logf("repair message: %q", repair.Messages[len(repair.Messages)-1].Content.Text)

	again, err := acct.Chat(ctx, repair)
	var se2 *plexon.SchemaError
	if err != nil && !errors.As(err, &se2) {
		t.Fatal(err)
	}
	if again == nil {
		t.Fatal("no response to the repair request")
	}
	t.Logf("second answer matches B: %v, %q, charge %.6f credits", se2 == nil, again.Response, again.Metered.Credits())
	if se2 != nil {
		for _, p := range se2.Problems {
			t.Logf("problem after repair: %s", p)
		}
	}
}

func TestLive14ToolChoiceNone(t *testing.T) {
	acct := liveStructured(t)
	ctx := liveCtx(t, 3*time.Minute)
	tool := plexon.Tool{
		Name:        "get_weather",
		Description: "The current weather in a city.",
		InputSchema: map[string]any{"type": "object", "properties": map[string]any{"city": map[string]any{"type": "string"}}, "required": []string{"city"}},
	}
	resp, err := acct.Chat(ctx, plexon.ChatRequest{
		Messages:    []plexon.Message{plexon.UserText("What is the weather in Athens right now?")},
		Tools:       []plexon.Tool{tool},
		ToolChoice:  plexon.ToolChoiceNone,
		SmallPrompt: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("answer: %q metered=%+v", resp.Response, resp.Metered)
	if len(resp.ToolCalls) != 0 {
		t.Errorf("the model called a tool under tool_choice none: %+v", resp.ToolCalls)
	}
	if strings.TrimSpace(resp.Response) == "" {
		t.Error("no text in the answer")
	}
}

// liveKayakMarkdown is an invented kayak club's handbook, the knowledge
// test's markdown file.
const liveKayakMarkdown = `# Harbour Kayak Club handbook

## Prices

A single kayak rents for 18 euros an hour, or 60 euros for the whole day.
A double kayak rents for 28 euros an hour. Members pay half price on weekdays.

## Safety rules

Every paddler wears a buoyancy aid on the water, whatever the weather.
Nobody paddles alone after sunset, and every boat carries a whistle.

## Opening hours

The boathouse opens at 8:00 and closes at 19:00, from April to October.
`

// liveKayakGreek is the same club's safety rules in Greek, which the test
// sends encoded as windows-1253.
const liveKayakGreek = "Κανόνες ασφαλείας του ομίλου.\n\n" +
	"Το σωσίβιο είναι υποχρεωτικό για κάθε κωπηλάτη στο νερό.\n" +
	"Κανείς δεν κάνει κουπί μόνος του μετά τη δύση του ηλίου.\n"

// liveWindows1253 encodes s as windows-1253. It knows ASCII and the Greek
// block U+0391 to U+03CE, which windows-1253 holds in order from 0xC1, and
// fails the test on any other character.
func liveWindows1253(t *testing.T, s string) []byte {
	t.Helper()
	out := make([]byte, 0, len(s))
	for _, r := range s {
		switch {
		case r < 0x80:
			out = append(out, byte(r))
		case r >= 0x0391 && r <= 0x03CE && r != 0x03A2:
			out = append(out, byte(r-0x0391+0xC1))
		default:
			t.Fatalf("the test's windows-1253 table has no byte for %q", r)
		}
	}
	return out
}

// liveScannedPDF is a PDF of one page with an empty content stream, which is
// what a scanned page looks like to a text reader: the bytes the server's own
// pdftest.Build writes for one empty page.
func liveScannedPDF() []byte {
	var buf bytes.Buffer
	var offsets []int
	obj := func(body string) {
		offsets = append(offsets, buf.Len())
		fmt.Fprintf(&buf, "%d 0 obj\n%s\nendobj\n", len(offsets), body)
	}
	buf.WriteString("%PDF-1.4\n")
	obj("<< /Type /Catalog /Pages 2 0 R >>")
	obj("<< /Type /Pages /Kids [4 0 R] /Count 1 >>")
	obj("<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>")
	obj("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Resources << /Font << /F1 3 0 R >> >> /Contents 5 0 R >>")
	obj("<< /Length 0 >>\nstream\n\nendstream")
	xref := buf.Len()
	fmt.Fprintf(&buf, "xref\n0 %d\n0000000000 65535 f \n", len(offsets)+1)
	for _, off := range offsets {
		fmt.Fprintf(&buf, "%010d 00000 n \n", off)
	}
	fmt.Fprintf(&buf, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(offsets)+1, xref)
	return buf.Bytes()
}

// liveUUID answers a random version 4 UUID, an id no store or document has.
func liveUUID() string {
	var b [16]byte
	rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// liveLoopback reports a base URL on this machine: one server instance,
// whose catalog is never stale.
func liveLoopback(base string) bool {
	u, err := url.Parse(base)
	if err != nil {
		return false
	}
	if u.Hostname() == "localhost" {
		return true
	}
	ip := net.ParseIP(u.Hostname())
	return ip != nil && ip.IsLoopback()
}

// liveUpload uploads data under up, trying again, a few times and a few
// seconds apart, while the server answers knowledge_busy. The library reads
// the file whole on every try, so each try gets a fresh reader.
func liveUpload(t *testing.T, ctx context.Context, c *plexon.Client, storeID string, up plexon.KnowledgeUpload, data []byte) (*plexon.KnowledgeDocument, error) {
	t.Helper()
	for try := 1; ; try++ {
		up.File = bytes.NewReader(data)
		doc, err := c.UploadKnowledgeDocument(ctx, storeID, up)
		if !errors.Is(err, plexon.ErrKnowledgeBusy) || try >= 4 {
			return doc, err
		}
		t.Logf("upload of %s try %d: the server is busy, trying again in 5 seconds", up.Filename, try)
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(5 * time.Second):
		}
	}
}

// liveStoreDocument reads the store and answers its document named name.
func liveStoreDocument(t *testing.T, ctx context.Context, c *plexon.Client, storeID, name string) (plexon.KnowledgeDocument, bool) {
	t.Helper()
	detail, err := c.KnowledgeStore(ctx, storeID)
	if err != nil {
		t.Fatalf("read the store: %v", err)
	}
	for _, d := range detail.Documents {
		if d.Name == name {
			return d, true
		}
	}
	return plexon.KnowledgeDocument{}, false
}

// TestLive17Knowledge makes one knowledge store, fills it, calls the two
// knowledge tools on it, makes one chat call with Knowledge naming it, and
// deletes it. Every write goes to that store alone:
// the test never changes or deletes a store it did not make. Managing the
// store is free; the tools step makes six served calls, 0.6 credits, and the
// chat step one call, the model's cost plus 0.1 credit, all charged to the
// account PLEXON_LIVE_HANDLE names (plexon-go-live when unset: one
// fixed handle, so only the first run makes an account).
func TestLive17Knowledge(t *testing.T) {
	if os.Getenv("PLEXON_LIVE_KNOWLEDGE") == "" {
		t.Skip("set PLEXON_LIVE_KNOWLEDGE=1 to make, fill, search and delete a knowledge store")
	}
	c := liveClient(t)
	acct := c.Account(cmp.Or(os.Getenv("PLEXON_LIVE_HANDLE"), "plexon-go-live"), plexon.WithCustomer("live+test"))

	// A timeout of the test binary (10 minutes by default for all the live
	// tests together) ends the process without running any cleanup, so the
	// store would stay. The cleanup needs up to two minutes: every context
	// below ends before that margin, and the test does not start with less
	// than five minutes left.
	const cleanupMargin = 150 * time.Second
	deadline, hasDeadline := t.Deadline()
	if hasDeadline && time.Until(deadline) < 5*time.Minute {
		t.Skip("less than five minutes are left before the test binary times out, and a timeout runs no cleanup: run with -timeout 30m")
	}
	kctx := func(t *testing.T, d time.Duration) context.Context {
		if hasDeadline {
			d = min(d, time.Until(deadline)-cleanupMargin)
		}
		return liveCtx(t, d)
	}

	// now and the random part make every name of this run its own, also
	// for two runs in the same second.
	now := time.Now().Unix()
	var rnd [3]byte
	rand.Read(rnd[:])
	run := fmt.Sprintf("%d-%x", now, rnd)
	name := "plexon-go live test " + run
	alias := "plexon-go-live-" + run + "-a"
	const mdName, greekName, scanName = "kayak-club.md", "greek.txt", "scan.pdf"

	// lastWrite is when the test last changed a store or a document. Another
	// server instance may serve a catalog loaded up to a minute before it.
	var lastWrite time.Time
	wrote := func() { lastWrite = time.Now() }

	// made holds every store this test made. The cleanup is registered
	// before the create: it deletes each store by its id and every store
	// whose name begins with this run's name (a create that committed but
	// answered an error left one only the name finds), also after a failure,
	// then checks the list no longer holds any.
	var made []string
	ours := func(s plexon.KnowledgeStore) bool {
		return slices.Contains(made, s.ID) || strings.HasPrefix(s.Name, name)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		if list, err := c.KnowledgeStores(ctx); err != nil {
			t.Errorf("list the stores before the delete: %v", err)
		} else {
			for _, s := range list.Stores {
				if strings.HasPrefix(s.Name, name) && !slices.Contains(made, s.ID) {
					made = append(made, s.ID)
				}
			}
		}
		for _, id := range made {
			if err := c.DeleteKnowledgeStore(ctx, id); err != nil && !errors.Is(err, plexon.ErrKnowledgeStoreNotFound) {
				t.Errorf("delete store %s: %v", id, err)
			}
		}
		list, err := c.KnowledgeStores(ctx)
		if err != nil {
			t.Errorf("list the stores after the delete: %v", err)
			return
		}
		for _, s := range list.Stores {
			if ours(s) {
				t.Errorf("store %s (%s) is still listed after its delete", s.ID, s.Slug)
			}
		}
	})

	store, err := c.CreateKnowledgeStore(kctx(t, time.Minute), name,
		plexon.WithStoreDescription("An invented kayak club's prices and safety rules, made by the plexon-go live test and deleted at its end."),
		plexon.WithStoreAliases(alias))
	wrote()
	if err != nil {
		t.Fatal(err)
	}
	made = append(made, store.ID)
	t.Logf("made store %s, slug %s", store.ID, store.Slug)

	t.Run("stores", func(t *testing.T) {
		ctx := kctx(t, 2*time.Minute)
		if store.Name != name || store.Description == "" || !slices.Equal(store.Aliases, []string{alias}) || store.SourceKind != plexon.KnowledgeSourceUpload || store.Documents != 0 {
			t.Errorf("created %+v", store)
		}
		list, err := c.KnowledgeStores(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("the company has %d stores, %d of %d bytes used", len(list.Stores), list.UsedBytes, list.CapBytes)
		if !slices.ContainsFunc(list.Stores, func(s plexon.KnowledgeStore) bool { return s.ID == store.ID }) {
			t.Errorf("the list does not hold store %s", store.ID)
		}
		if list.CapBytes <= 0 {
			t.Errorf("cap_bytes = %d", list.CapBytes)
		}
		detail, err := c.KnowledgeStore(ctx, store.ID)
		if err != nil {
			t.Fatal(err)
		}
		if detail.Store.ID != store.ID || len(detail.Documents) != 0 {
			t.Errorf("a new store's detail: %+v", detail)
		}

		again := name + " again"
		dup, err := c.CreateKnowledgeStore(ctx, again, plexon.WithStoreSlug(store.Slug))
		wrote()
		if dup != nil {
			made = append(made, dup.ID)
		}
		if !errors.Is(err, plexon.ErrKnowledgeSlugTaken) {
			t.Errorf("a create with a slug in use: %v, want knowledge_slug_taken", err)
		}
		if list, err := c.KnowledgeStores(ctx); err != nil {
			t.Error(err)
		} else {
			for _, s := range list.Stores {
				if s.Name == again {
					t.Errorf("the refused create made store %s", s.ID)
					if !slices.Contains(made, s.ID) {
						made = append(made, s.ID)
					}
				}
			}
		}

		renamed := name + " renamed"
		got, err := c.RenameKnowledgeStore(ctx, store.ID, renamed)
		wrote()
		if err != nil {
			t.Fatal(err)
		}
		if got.Name != renamed || got.Slug != store.Slug {
			t.Errorf("renamed %+v", got)
		}

		slug := "plexon-go-live-" + run
		aliases := []string{"plexon-go-live-" + run + "-b", "plexon-go-live-" + run + "-c"}
		_, err = c.UpdateKnowledgeStore(ctx, store.ID, plexon.WithStoreSlug(slug), plexon.WithStoreAliases(aliases...))
		wrote()
		if err != nil {
			t.Fatal(err)
		}
		detail, err = c.KnowledgeStore(ctx, store.ID)
		if err != nil {
			t.Fatal(err)
		}
		if detail.Store.Slug != slug || detail.Store.Name != renamed || !slices.Equal(detail.Store.Aliases, aliases) {
			t.Errorf("after the update: %+v", detail.Store)
		}
		cleared, err := c.UpdateKnowledgeStore(ctx, store.ID, plexon.WithoutStoreAliases())
		wrote()
		if err != nil {
			t.Fatal(err)
		}
		if len(cleared.Aliases) != 0 || cleared.Slug != slug {
			t.Errorf("after removing the aliases: %+v", cleared)
		}
	})

	uploaded := t.Run("uploads", func(t *testing.T) {
		ctx := kctx(t, 5*time.Minute)
		md := plexon.KnowledgeUpload{Filename: mdName, Path: "live"}
		doc, err := liveUpload(t, ctx, c, store.ID, md, []byte(liveKayakMarkdown))
		wrote()
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("markdown: %s %s, %d passages, %s", doc.ID, doc.Status, doc.Passages, doc.MediaType)
		if doc.Status != plexon.KnowledgeDocumentReady || doc.Passages == 0 || doc.MediaType != "text/markdown" || doc.Path != "live" || doc.Name != mdName || doc.Unchanged {
			t.Errorf("the markdown upload answered %+v", doc)
		}
		same, err := liveUpload(t, ctx, c, store.ID, md, []byte(liveKayakMarkdown))
		wrote()
		if err != nil {
			t.Fatal(err)
		}
		if !same.Unchanged || same.ID != doc.ID {
			t.Errorf("the same bytes again answered %+v, want unchanged with id %s", same, doc.ID)
		}

		greek := liveWindows1253(t, liveKayakGreek)
		if utf8.Valid(greek) {
			t.Fatal("the windows-1253 bytes read as UTF-8, so the refusal cannot be tested")
		}
		_, err = liveUpload(t, ctx, c, store.ID, plexon.KnowledgeUpload{Filename: greekName}, greek)
		wrote()
		var notUTF8 *plexon.KnowledgeNotUTF8Error
		if !errors.As(err, &notUTF8) || notUTF8.DocumentID == "" || !errors.Is(err, plexon.ErrKnowledgeFileNotUTF8) {
			t.Fatalf("windows-1253 with no encoding: %v, want a KnowledgeNotUTF8Error with a document id", err)
		}
		if d, ok := liveStoreDocument(t, ctx, c, store.ID, greekName); !ok || d.Status != plexon.KnowledgeDocumentFailed || d.ErrorCode != plexon.KeyKnowledgeFileNotUTF8 || d.ID != notUTF8.DocumentID {
			t.Errorf("the refused Greek file in the store: %+v (found %v), want failed %s", d, ok, notUTF8.DocumentID)
		}
		gr, err := liveUpload(t, ctx, c, store.ID, plexon.KnowledgeUpload{Filename: greekName, Encoding: "windows-1253"}, greek)
		wrote()
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("Greek with its encoding: %s %s, %d passages, %s", gr.ID, gr.Status, gr.Passages, gr.MediaType)
		if gr.Status != plexon.KnowledgeDocumentReady || gr.Passages == 0 {
			t.Errorf("the Greek file with its encoding answered %+v", gr)
		}
		if d, ok := liveStoreDocument(t, ctx, c, store.ID, greekName); !ok || d.Status == plexon.KnowledgeDocumentFailed {
			t.Errorf("after the second upload the store holds %+v (found %v)", d, ok)
		}

		_, err = liveUpload(t, ctx, c, store.ID, plexon.KnowledgeUpload{Filename: scanName}, liveScannedPDF())
		wrote()
		var scanned *plexon.KnowledgeScannedError
		if !errors.As(err, &scanned) || scanned.DocumentID == "" || !errors.Is(err, plexon.ErrKnowledgeFileScanned) {
			t.Fatalf("a PDF with no text: %v, want a KnowledgeScannedError with a document id", err)
		}
		if d, ok := liveStoreDocument(t, ctx, c, store.ID, scanName); !ok || d.Status != plexon.KnowledgeDocumentFailed || d.ErrorCode != plexon.KeyKnowledgeFileScanned {
			t.Errorf("the refused PDF in the store: %+v (found %v)", d, ok)
		}
		err = c.DeleteKnowledgeDocument(ctx, store.ID, scanned.DocumentID)
		wrote()
		if err != nil {
			t.Fatal(err)
		}
		if d, ok := liveStoreDocument(t, ctx, c, store.ID, scanName); ok {
			t.Errorf("the deleted PDF is still in the store: %+v", d)
		}

		_, err = liveUpload(t, ctx, c, store.ID, plexon.KnowledgeUpload{Filename: "notes.zip"}, []byte("PK\x03\x04 not an archive"))
		wrote()
		if !errors.Is(err, plexon.ErrKnowledgeFormatUnsupported) {
			t.Errorf("a zip: %v, want knowledge_format_unsupported", err)
		}
	})

	t.Run("not found", func(t *testing.T) {
		ctx := kctx(t, 2*time.Minute)
		ghost := liveUUID()
		if _, err := c.KnowledgeStore(ctx, ghost); !errors.Is(err, plexon.ErrKnowledgeStoreNotFound) {
			t.Errorf("read an unknown store: %v", err)
		}
		_, err := c.UploadKnowledgeDocument(ctx, ghost, plexon.KnowledgeUpload{File: strings.NewReader("# Nothing\n\nNo store holds this.\n"), Filename: "ghost.md"})
		if !errors.Is(err, plexon.ErrKnowledgeStoreNotFound) {
			t.Errorf("upload to an unknown store: %v", err)
		}
		if err := c.DeleteKnowledgeStore(ctx, ghost); !errors.Is(err, plexon.ErrKnowledgeStoreNotFound) {
			t.Errorf("delete an unknown store: %v", err)
		}
		if _, err := c.EmptyKnowledgeStore(ctx, ghost); !errors.Is(err, plexon.ErrKnowledgeStoreNotFound) {
			t.Errorf("empty an unknown store: %v", err)
		}
		if err := c.DeleteKnowledgeDocument(ctx, store.ID, liveUUID()); !errors.Is(err, plexon.ErrKnowledgeDocumentNotFound) {
			t.Errorf("delete an unknown document: %v", err)
		}
	})

	if !uploaded {
		t.Log("the knowledge tools are not called: the uploads did not finish")
		return
	}

	ran := false
	tools := t.Run("tools", func(t *testing.T) {
		if hasDeadline && time.Until(deadline) < cleanupMargin+65*time.Second+4*time.Minute {
			t.Skip("too little time is left before the test binary times out to wait out the catalogs, call the tools and still clean up: run with -timeout 30m")
		}
		// Another server instance keeps a store's catalog for up to 60
		// seconds, and one loaded before the test's last write refuses the
		// store or lists the company without it. Wait until 65 seconds after
		// that write; a server on this machine is one instance.
		if base := os.Getenv("PLEXON_BASE_URL"); !liveLoopback(base) {
			if wait := time.Until(lastWrite.Add(65 * time.Second)); wait > 0 {
				t.Logf("waiting %s for the other instances' catalogs to pass the last write", wait.Round(time.Second))
				time.Sleep(wait)
			}
		} else {
			t.Log("the server is on this machine: no catalog to wait out")
		}

		detail, err := c.KnowledgeStore(liveCtx(t, time.Minute), store.ID)
		if err != nil {
			t.Fatal(err)
		}
		slug := detail.Store.Slug

		// Every served answer names its fee; a refusal names none and is free.
		var served int
		var spent int64
		fee := func(what string, m *plexon.KnowledgeMetered) {
			served++
			if m == nil || m.CostMicrocredits <= 0 {
				t.Errorf("%s: a served answer with no fee: %+v", what, m)
				return
			}
			spent += m.CostMicrocredits
		}
		defer func() {
			t.Logf("%d served calls; the answers named %d microcredits (%.2f credits)", served, spent, float64(spent)/1e6)
		}()

		// A store made seconds ago can be unknown, for up to a minute, to
		// another instance of the server. That refusal is free: wait and ask
		// again, at most 7 times.
		search := plexon.KnowledgeSearchRequest{
			Query:      "How much does a single kayak cost for an hour?",
			Queries:    []string{"σωσίβιο υποχρεωτικό"},
			Stores:     []string{store.ID},
			MaxResults: 5,
		}
		var found *plexon.KnowledgeSearchResult
		for try := 1; ; try++ {
			found, err = acct.KnowledgeSearch(liveCtx(t, 90*time.Second), search)
			var refused *plexon.ToolError
			if !errors.As(err, &refused) || try > 7 {
				t.Logf("search answered on try %d", try)
				break
			}
			t.Logf("search try %d refused, free: %s", try, refused.Message)
			time.Sleep(10 * time.Second)
		}
		if err != nil {
			t.Fatalf("search: %v", err)
		}
		fee("search", found.Metered)
		var docs []string
		for i, h := range found.Results {
			t.Logf("result %d: %s, %s, %v, score %v, match %v", i, h.Store, h.Document, h.Path, h.Score, h.Match)
			if h.Ref == "" || h.Store != slug || h.Document == "" || h.Score <= 0 {
				t.Errorf("result %d: %+v", i, h)
			}
			if !slices.Contains(docs, h.Document) {
				docs = append(docs, h.Document)
			}
		}
		from := func(name string) bool {
			return slices.ContainsFunc(docs, func(d string) bool { return strings.HasSuffix(d, name) })
		}
		if !from(mdName) || !from(greekName) {
			t.Errorf("the results came from %v, want both %s and %s", docs, mdName, greekName)
		}
		if len(found.Results) == 0 {
			t.Fatal("the search found nothing")
		}

		ref := found.Results[0].Ref
		around, err := acct.KnowledgeRead(liveCtx(t, 90*time.Second), plexon.KnowledgeReadRequest{Ref: ref, Before: 1, After: 1})
		if err != nil {
			t.Fatalf("read the ref: %v", err)
		}
		fee("ref read", around.Metered)
		if around.Kind() != plexon.KnowledgeReadPassages || !slices.ContainsFunc(around.Passages, func(p plexon.KnowledgePassage) bool { return p.Ref == ref }) {
			t.Errorf("the ref read is a %q read of %d passages, without the ref's own", around.Kind(), len(around.Passages))
		}

		list, err := acct.KnowledgeRead(liveCtx(t, 90*time.Second), plexon.KnowledgeReadRequest{Store: store.ID})
		if err != nil {
			t.Fatalf("list the documents: %v", err)
		}
		fee("documents", list.Metered)
		var mdDoc string
		for _, d := range list.Documents {
			t.Logf("document %s: %d passages, %d characters", d.Document, d.Passages, d.Chars)
			if strings.HasSuffix(d.Document, mdName) {
				mdDoc = d.Document
			}
		}
		if list.Kind() != plexon.KnowledgeReadDocuments || list.Total != 2 || len(list.Documents) != 2 || mdDoc == "" {
			t.Errorf("the documents read: kind %q, total %d, %d documents", list.Kind(), list.Total, len(list.Documents))
		}
		if mdDoc == "" {
			t.Fatal("the list does not name the markdown file")
		}

		outline, err := acct.KnowledgeRead(liveCtx(t, 90*time.Second), plexon.KnowledgeReadRequest{Store: store.ID, Document: mdDoc})
		if err != nil {
			t.Fatalf("read the outline: %v", err)
		}
		fee("outline", outline.Metered)
		if outline.Kind() != plexon.KnowledgeReadOutline || outline.Pages < 1 || len(outline.Outline) == 0 {
			t.Errorf("the outline read: kind %q, %d pages, %d entries", outline.Kind(), outline.Pages, len(outline.Outline))
		}
		for i, e := range outline.Outline {
			if e.Ref == "" {
				t.Errorf("outline entry %d %v has no ref", i, e.Path)
			}
		}

		page, err := acct.KnowledgeRead(liveCtx(t, 90*time.Second), plexon.KnowledgeReadRequest{Store: store.ID, Document: mdDoc, Page: 1})
		if err != nil {
			t.Fatalf("read page 1: %v", err)
		}
		fee("page", page.Metered)
		if page.Kind() != plexon.KnowledgeReadPage || !strings.Contains(strings.ToLower(page.Text), "kayak") {
			t.Errorf("the page read: kind %q, page %d of %d, %d characters", page.Kind(), page.Page, page.Pages, len(page.Text))
		}

		stores, err := acct.KnowledgeRead(liveCtx(t, 90*time.Second), plexon.KnowledgeReadRequest{})
		if err != nil {
			t.Fatalf("list the stores: %v", err)
		}
		fee("stores", stores.Metered)
		listed := slices.ContainsFunc(stores.Stores, func(s plexon.KnowledgeStoreEntry) bool { return s.Store == slug })
		switch {
		case stores.Kind() != plexon.KnowledgeReadStores:
			t.Errorf("the stores read is a %q read", stores.Kind())
		case !listed && stores.Total > len(stores.Stores):
			t.Logf("the test's store is not on the first page of %d stores", stores.Total)
		case !listed:
			t.Errorf("the stores read does not list %s: %d stores", slug, len(stores.Stores))
		}
		if served != 6 {
			t.Errorf("%d served calls, want 6", served)
		}

		_, err = acct.KnowledgeSearch(liveCtx(t, 90*time.Second), plexon.KnowledgeSearchRequest{Query: "kayak", Stores: []string{fmt.Sprintf("plexon-go-live-%d-nobody", now)}})
		var refused *plexon.ToolError
		if !errors.As(err, &refused) {
			t.Errorf("a search of a store nobody has: %v, want a ToolError", err)
		} else {
			t.Logf("unknown store, refused and free: %s", refused.Message)
		}
		_, err = acct.KnowledgeRead(liveCtx(t, 90*time.Second), plexon.KnowledgeReadRequest{Ref: fmt.Sprintf("kp_not_a_ref_%d", now)})
		if !errors.As(err, &refused) {
			t.Errorf("a read of a ref that is not one: %v, want a ToolError", err)
		} else {
			t.Logf("not a ref, refused and free: %s", refused.Message)
		}
		ran = true
	})
	// t.Run answers true for a step that skipped, so ran says the step went
	// to its end and the catalogs were waited out.
	if !tools || !ran {
		t.Log("the chat call with knowledge is not made: the tools step did not finish")
		return
	}

	// One chat call that names the store in Knowledge: the server searches it
	// for the question and hands the passages to the model. The tools step
	// already waited out the other instances' catalogs.
	t.Run("chat with knowledge", func(t *testing.T) {
		if hasDeadline && time.Until(deadline) < cleanupMargin+2*time.Minute {
			t.Skip("too little time is left before the test binary times out to make the chat call and still clean up: run with -timeout 30m")
		}
		detail, err := c.KnowledgeStore(liveCtx(t, time.Minute), store.ID)
		if err != nil {
			t.Fatal(err)
		}
		slug := detail.Store.Slug
		// A stream, so the real knowledge frame is read off the wire: it
		// must be the first event, before any piece of the reply.
		s, err := acct.ChatStream(kctx(t, 90*time.Second), plexon.ChatRequest{
			Messages:     []plexon.Message{plexon.UserText("How much does a single kayak cost for an hour?")},
			Instructions: "Answer in one short sentence, from the passages you are given.",
			SmallPrompt:  true,
			Knowledge:    &plexon.KnowledgeAsk{Stores: []string{store.ID}},
		})
		if err != nil {
			t.Fatal(err)
		}
		if !s.Next() {
			s.Close()
			t.Fatalf("the stream ended before its first event: %v", s.Err())
		}
		if first := s.Event(); first.Type != plexon.ChatKnowledge || first.Knowledge == nil {
			t.Errorf("the first event is a %q event, want the knowledge event", first.Type)
		}
		resp, err := s.Collect()
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("answer: %s", resp.Response)
		k := resp.Knowledge
		if k == nil {
			t.Fatal("the answer carries no knowledge: the server did not read the field")
		}
		t.Logf("knowledge: served %v, %d passages, %d characters, reason %q", k.Served, len(k.Passages), k.Chars, k.Reason)
		if !k.Served || k.Reason != "" {
			t.Errorf("knowledge was not served: %+v", k)
		}
		if !slices.ContainsFunc(k.Passages, func(p plexon.KnowledgeUsagePassage) bool { return p.Store == slug && p.Ref != "" && p.Document != "" }) {
			t.Errorf("no passage came from store %s: %+v", slug, k.Passages)
		}
		const fee = 100000 // 0.1 credit, inside the call's own charge
		if resp.Metered == nil || resp.Metered.CostMicrocredits < fee {
			t.Errorf("metered = %+v, want at least the fee of %d microcredits", resp.Metered, fee)
		}
	})

	// Last, the store is emptied: its documents go and the store stays, under
	// the same id, slug and aliases. The cleanup deletes it.
	t.Run("empty", func(t *testing.T) {
		ctx := kctx(t, 2*time.Minute)
		before, err := c.KnowledgeStore(ctx, store.ID)
		if err != nil {
			t.Fatal(err)
		}
		removed, err := c.EmptyKnowledgeStore(ctx, store.ID)
		wrote()
		if err != nil || removed == 0 || removed != len(before.Documents) {
			t.Fatalf("removed %d of %d documents: %v", removed, len(before.Documents), err)
		}
		after, err := c.KnowledgeStore(ctx, store.ID)
		if err != nil {
			t.Fatal(err)
		}
		if len(after.Documents) != 0 || after.Store.ID != before.Store.ID || after.Store.Slug != before.Store.Slug ||
			!slices.Equal(after.Store.Aliases, before.Store.Aliases) {
			t.Errorf("the store after: %+v with %d documents", after.Store, len(after.Documents))
		}
		if again, err := c.EmptyKnowledgeStore(ctx, store.ID); err != nil || again != 0 {
			t.Errorf("a second time: removed %d, %v", again, err)
		}
	})
}
