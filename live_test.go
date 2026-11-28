package plexon_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/hellenic-development/plexon-go"
)

// The live tests call a real server and spend real credits. They are skipped
// unless PLEXON_BASE_URL and PLEXON_COMPANY_KEY are set.
//
//	PLEXON_LIVE_MEDIA=1  also makes one picture, one clip and one song
//	PLEXON_LIVE_MONEY=1  also moves one dollar to the pool and one to an account
//	PLEXON_LIVE_GROUP    a user group's id or slug, to send as X-Plexon-Group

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
	for e, err := range c.PoolUsage(ctx, plexon.HistoryQuery{Customer: "live+test", From: time.Now().Add(-time.Hour)}) {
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
