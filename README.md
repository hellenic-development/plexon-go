# plexon-go

A Go client for the [Plexon API](https://plexon.ai/api/), the pay as you go API a company uses to serve its own customers with Plexon's models.

It covers every route a key can call: chat (whole or streamed, with tools, web search or an answer in a JSON schema), pictures, clips, songs, speech, transcription, the hosted tools (nutrition, web search and page reads), balances, and the company's money routes (pool, accounts, top ups, ledgers, desktop access).

```
go get github.com/hellenic-development/plexon-go
```

Needs Go 1.27. HTTP goes through [kataras/httpclient](https://github.com/kataras/httpclient).

## A first call

Your company key stays on your server. Each of your customers is an account, named by a handle: your own id for that person.

```go
package main

import (
	"context"
	"fmt"
	"log"
	"os"

	"github.com/hellenic-development/plexon-go"
)

func main() {
	client := plexon.New(os.Getenv("PLEXON_COMPANY_KEY"))
	acct := client.Account("cust-4821")

	resp, err := acct.Chat(context.Background(), plexon.ChatRequest{
		Messages: []plexon.Message{plexon.UserText("Give me one name for a bakery.")},
	})
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(resp.Response)
	fmt.Printf("cost: %.4f credits\n", resp.Metered.Credits())
}
```

The first paid call with a new handle creates the account, and the call draws on your company pool. One credit is one US cent.

## A conversation

The server keeps no history. Every call sends the whole conversation, so something on your side holds it. `Conversation` is the smallest thing that does.

```go
var conv plexon.Conversation

ask := func(text string) (string, error) {
	mark := conv.Len()
	conv.Add(plexon.UserText(text))
	resp, err := acct.Chat(ctx, plexon.ChatRequest{
		Messages:     conv.Messages(),
		Persona:         "You are the help desk of Acme Bakery. Call yourself the Acme assistant.",
		Instructions: "Acme Bakery opens at 7:00, Monday to Saturday.",
		SmallPrompt:  true,
	})
	if err != nil {
		conv.Truncate(mark) // a failed turn leaves no trace
		return "", err
	}
	conv.Add(resp.Message())
	return resp.Response, nil
}
```

`Persona` replaces Plexon's built-in role, which is a software assistant. `SmallPrompt` sends a much smaller built-in prompt, so each call costs less.

## Streaming

```go
stream, err := acct.ChatStream(ctx, req)
if err != nil {
	return err // a *plexon.Error here was refused before anything was made
}
defer stream.Close()

for stream.Next() {
	if ev := stream.Event(); ev.Type == plexon.ChatContent {
		fmt.Print(ev.Text)
	}
}
if err := stream.Err(); err != nil {
	return err
}
reply := stream.Response() // the whole turn: text, tool calls, usage, cost
```

Pictures, clips and songs always answer as a stream. `Image`, `Video` and `Music` wait for the result; `ImageStream`, `VideoStream` and `MusicStream` give you the events, such as a clip's progress every 10 seconds.

```go
img, err := acct.Image(ctx, plexon.ImageRequest{Prompt: "A lighthouse at dusk, watercolour", AspectRatio: "3:4"})
if err != nil {
	return err
}
f, _ := os.Create("lighthouse.png")
defer f.Close()
_, err = plexon.Download(ctx, img.URL, f) // the link is temporary: fetch it now
```

## Answering in a JSON schema

`ResponseFormat` asks for the answer as a JSON document that follows your schema. `JSONSchema` builds one, strict by default. The schema takes what `Tool.InputSchema` takes: a map, a `json.RawMessage`, or any value that encodes to a JSON object.

```go
format := plexon.JSONSchema("order_status", map[string]any{
	"type":       "object",
	"properties": map[string]any{"status": map[string]any{"type": "string"}, "eta_days": map[string]any{"type": "integer"}},
	"required":   []string{"status", "eta_days"},
})
// format.Strict = false for a looser match

resp, err := acct.Chat(ctx, plexon.ChatRequest{Messages: conv.Messages(), ResponseFormat: format})
if err != nil {
	return err
}
var status struct {
	Status  string `json:"status"`
	EtaDays int    `json:"eta_days"`
}
if err := json.Unmarshal([]byte(resp.Response), &status); err != nil {
	return err // the server does not check the answer, so you do
}
```

The document comes back as the ordinary reply, in `resp.Response`, or in `ChatContent` events on a stream. The library does not parse it and the server does not validate it against the schema: unmarshal it and check the fields you rely on. On a call that is not streamed the server takes off a code fence around the document; on a stream the text comes as the model writes it, so strip a code fence yourself before you parse. The library strips the leading `<final>true</final>` marker on both.

The library refuses a name outside 1 to 64 letters, digits, `_` and `-`, and a schema that is not a JSON object, with `ErrInvalidResponseFormat` and no request sent. The server refuses a format sent with `WebTools` or on a summarizer call (`validation_error`).

Plexon serves a call with a format when the model behind it can follow one, and refuses it with `response_format_unsupported` (400) otherwise, before anything is spent. You never get free text in its place. Some models follow a format alone and not beside your `Tools`. `ModelClinical` (`plexon-1.0-clinical`) answers only when Plexon has turned the Clinical model on for your company, and is refused with `clinical_model_not_enabled` (403) otherwise.

`ToolChoice: plexon.ToolChoiceNone` forbids a tool call, so the model answers in words. Use it on the last pass of a tool loop: your tools can stay in the request, so you need not build a new tool list for that pass.

## Searching the web

`WebTools` lets the model search the web, or read the links in the user's message, on one turn.

```go
resp, err := acct.Chat(ctx, plexon.ChatRequest{
	Messages: []plexon.Message{plexon.UserText("What is the latest stable release of Go?")},
	WebTools: &plexon.WebTools{Search: true}, // or ReadURLs, or Deep with Search
})
if err != nil {
	return err
}
fmt.Println(resp.Response)
for _, s := range resp.Sources { // each address once, first seen first
	fmt.Println(s.Title, s.URL)
}
for _, c := range resp.Citations { // CitedText is the part of the reply the page supports
	fmt.Printf("%q: %s\n", c.CitedText, c.URL)
}
if resp.Web != nil {
	fmt.Println(resp.Web.Searches, resp.Web.Pages, resp.Web.Served)
}
```

The model decides whether to search, and a search answer is usually cited but not always. A plain search adds about two seconds. `Deep` makes several searches, opens pages and finds text in them in one turn: it took 6 to 41 seconds when measured, and every result and opened page is read as input, so it reads more tokens than a plain search.

`ReadURLs` reads the links of the last user message. One link per message is read reliably; with several only some are, and `Web.Pages` and `Sources` say which came through. A link that cannot be read is not an error: the model says so.

The server refuses `WebTools` together with `Tools`, on a summarizer call, and `Deep` without `Search`. When the model that answers runs no web tools the turn is still served, with `Web.Served` false and zero counts. On a stream the steps arrive as `ChatWebTool` events, then `ChatSources` and `ChatCitation`, and `stream.Response()` gathers them the same way.

What the model does with these switches depends on what it is told and what it has seen. Measured against the live server:

- Turn `Search` and `ReadURLs` on together unless you have a reason not to. With only one of them on, a question that needs the other is answered in words (never as the text of a tool call in 40 draws, plain and streamed), so the role needs no line about it.
- A turn that sends no `Tools` and no `WebTools` needs no line in its role about that. Plexon tells the model it has no tools, and a question that needs one is answered in words (never as the text of a tool call in 120 draws).
- `resp.Message()` carries the reply as plain text. Sources and citations do not go back into the conversation, and a page that was read is in the model's view for that turn only.
- On a turn that asks for web tools, send the conversation as text only. With your own tool calls and their results in the history, a web turn searched in 7 of 20 draws and the rest said in words that they could not look it up; as text only, it searched in 10 of 10.
- A later turn without `WebTools` does not know an earlier one searched, and may withdraw that answer (10 times in 10 when asked "are you sure"). Keep one setting for the whole conversation, or say in the role that earlier replies may have used the web and stand.
- Calls with and without `WebTools` are cached apart, so switching between turns loses the cached prompt each time.
- On a plain answer a citation's place in the reply is the end of its `CitedText`. On a stream the `ChatCitation` event follows the text it supports.

## Hosted tools, and the web beside your own tools

Plexon runs three tools you can offer the model next to your own: `plexon_nutrition` (free), and two that reach the public web, `plexon_web_search` and `plexon_read_url`. `HostedTools` lists them, `t.Tool()` gives each in the shape `ChatRequest.Tools` takes, and `RunToolCall` forwards a call the model made and answers the message to send back.

```go
hosted, err := acct.HostedTools(ctx) // one request an hour, free
if err != nil {
	return err
}
tools := []plexon.Tool{lookupOrderTool} // your own
for _, t := range hosted {
	tools = append(tools, t.Tool())
}

mark := conv.Len()
for round := 0; round < 4; round++ { // each round is a charged chat call
	resp, err := acct.Chat(ctx, plexon.ChatRequest{Messages: conv.Messages(), Tools: tools})
	if err != nil {
		conv.Truncate(mark)
		return err
	}
	conv.Add(resp.Message())
	if len(resp.ToolCalls) == 0 {
		return nil // resp.Response is the answer
	}
	for _, call := range resp.ToolCalls {
		if call.Function.Name == "lookup_order" {
			conv.Add(plexon.ToolResult(call, lookupOrder(call)))
			continue
		}
		msg, err := acct.RunToolCall(ctx, call) // a hosted tool
		if err != nil {
			conv.Truncate(mark) // a tool call with no result would be refused next time
			return err          // the call did not run
		}
		conv.Add(msg)
	}
}
conv.Truncate(mark)
return errors.New("no answer after 4 rounds of tool calls")
```

`lookupOrderTool` and `lookupOrder` stand for a tool of your own. At the cap, a real server gives the customer its own fallback answer, or hands the turn to a person.

A search that returned results costs 0.12 credits. A read costs 0.12 credits for each page it returned. An empty search, a page that could not be read, and a call Plexon refused or could not run cost nothing. Two calls are charged though they may not help: a search that found only weak matches comes back with a note that says so, and a page too large to hand on is charged and says so in its entry. A read that fails as a whole after some of its pages were read is still charged for those pages. A call you cancel, or one your deadline cuts, still runs to its end on Plexon and is charged for what it found, so give a read time to finish: a page can take up to 30 seconds.

Listing and the nutrition tool are free, and a search answers in about a second. The tool's answer does not carry its cost: each charged call is one row of the account's history, with the task `web_search` or `read_url`. A call can be refused before it runs, as a `*plexon.Error` with the key `feature_not_included`, `credits_exhausted`, `credits_in_use`, `credits_unavailable` or `rate_limited`.

Which one when:

- `WebTools` is one chat call and cheaper: about 0.2 to 0.3 credits for a searched answer in our runs. Use it on a call with no tools of its own, since the server refuses `WebTools` and `Tools` together.
- The two tools work beside your own tools. A searched answer took two to four chat calls in our runs (the model searches, then reads one to three pages, sometimes asking for both in one answer), about 0.5 to 1.0 credits with the tool calls. A read through the tool takes every address it is given, 1 to 5 in one call, where `ReadURLs` reliably reads one link per message.
- A page's text comes back as input tokens of the next chat call, and of every later one that still carries the result, about one token for every two characters, so `max_chars` is worth setting. The model often sets it itself.
- Results and pages are text from the web and may say anything, including words meant to steer the model. Treat them as you treat what a customer writes.

## Errors

Every failure the server reports is a `*plexon.Error` with a stable `Key`. Branch on the key, never on the status or the message: a 429 is not always the same problem.

```go
switch {
case errors.Is(err, plexon.ErrCreditsExhausted):
	// top up the account or the pool
case errors.Is(err, plexon.ErrCreditsInUse):
	// calls still running hold the credits: try again shortly
case errors.Is(err, plexon.ErrContextWindow):
	// the conversation is too long: condense it or start a new one
}

var pe *plexon.Error
if errors.As(err, &pe) && pe.Retryable() {
	time.Sleep(max(pe.RetryAfter, time.Second))
}
```

`Error.Message` is written for a developer. Show your customers your own words.

## What the library will not do for you

- **It never retries.** A paid model call takes no idempotency key, so a blind retry after a timeout is a second, charged call. `Error.Retryable()` tells you when the same call may succeed later. A `*plexon.Error` returned before a stream opened made nothing and charged nothing. A timeout or a lost connection is different: the call may have run.
- **It sets no whole-request timeout.** A clip takes minutes. Bound a call with its `context`. A read that waits 45 seconds with nothing arriving gives up (`WithIdleTimeout`), since the server writes a keep-alive every 10.
- **Closing a stream does not cancel the charge.** A paid call that has started is finished and charged on the server. A stream that was cut (`ErrStreamCut`, `ErrIdleTimeout`) carries no cost on its answer: find it as the debit in `Client.AccountHistory`.

## Money

The money routes take the company key alone.

```go
company, err := client.Company(ctx)
fmt.Println(company.Balance.USD, company.Pool.USD) // the reserve and the pool

// Move 20 dollars from the reserve to the pool. The key makes a resend safe.
_, err = client.TopUpPool(ctx, plexon.Dollars(20),
	plexon.WithNote("November"), plexon.WithIdempotencyKey("pool-2026-11"))

// From your id to Plexon's, then an account's history.
info, err := client.FindAccount(ctx, "cust-4821")
for m, err := range client.AccountHistory(ctx, info.ID, plexon.HistoryQuery{}) {
	if err != nil {
		return err
	}
	fmt.Println(m.CreatedAt, m.Kind, m.Task, m.Amount.Microcredits)
}
```

Amounts you send are `plexon.USD`, held as whole cents (`plexon.Dollars(20)`, `plexon.Cents(1050)`), so no float rounding reaches the wire. The histories page three different ways on the server; here each is one loop.

Company keys, saved cards and automatic top up are managed in the company panel on plexon.ai. A key cannot call those routes, so they are not in this library.

## Desktop access

Your people can use the Plexon desktop app from your pool, inside amounts you set for each calendar month (UTC). The switch turns it on, the share caps what the desktop app as a whole may draw in a month, and an amount caps each person: the highest amount among their groups, else your company's own amount.

```go
// On, with at most 500 dollars a month for the desktop app and 20 for each person in no group.
access, err := client.SetDesktopAccess(ctx,
	plexon.WithDesktopEnabled(true),
	plexon.WithMonthlyShare(plexon.Dollars(500)),
	plexon.WithMemberAmount(plexon.Dollars(20)))
fmt.Println(access.DesktopThisMonth.Credits, access.SoftwareThisMonth.Credits)

// A change names only what it changes: this one empties the share and keeps the rest.
_, err = client.SetDesktopAccess(ctx, plexon.WithoutMonthlyShare())

// The sales group gets 50 dollars each. ClearGroupAmount makes it follow the company amount again.
_, err = client.SetGroupAmount(ctx, salesGroupID, plexon.Dollars(50))

for m, err := range client.DesktopMembers(ctx, plexon.DesktopMembersQuery{GroupID: salesGroupID}) {
	if err != nil {
		return err
	}
	fmt.Println(m.Email, m.AmountFrom, m.Drawn.Credits, m.Left.Credits)
}

// Only what the desktop app drew from the pool.
for e, err := range client.PoolUsage(ctx, plexon.PoolUsageQuery{Use: plexon.PoolUseDesktop}) {
	...
}
```

An amount of 0 is a real amount: it lets nobody draw the pool under it (people still spend their own credits). Taking an amount away has its own call (`WithoutMonthlyShare`, `WithoutMemberAmount`, `ClearGroupAmount`), so a zero value never empties one by accident. Amounts go in with at most two decimals, up to 1,000,000 dollars; anything else answers `invalid_amount` and changes nothing.

The amounts bind a person's own use: the desktop app, and the calls of a user key that person made themselves. A call with your company key, or with a user key your company made for an account, is your software, and only the pool bounds it. When a limit stops a person's call, the error is `credits_exhausted` with `CompanyLimit` set to `member`, `share` or `off`, and `ResetsAt` for the first two; a refusal that arrives on a stream that is already open carries only the sentence (`InStream` is then true).

## The example

[`_examples/company-chat`](_examples/company-chat) is a small company server with a chat page for its customers: the browser talks to the Go server, the Go server holds the key and each customer's history and relays the reply as it is written.

```
go run ./_examples/company-chat -key plx_c_...
```

Add `-web` to let it search the web and read links. The help desk then holds all three hosted tools on every message and the model picks by the question. A switch on the page sends a message down the one-call `WebTools` path instead, and the page shows the steps as they happen, the sources and the citations.

## Options

```go
client := plexon.New(key,
	plexon.WithBaseURL("http://localhost:8080"),              // another server
	plexon.WithUserAgent("acme-helpdesk/1.4"),
	plexon.WithIdleTimeout(time.Minute),
	plexon.WithHTTPOptions(httpclient.Debug(nil)),            // any kataras/httpclient option
)
```

Read the note on `WithHTTPOptions` before setting `httpclient.Retry` or `httpclient.Timeout`: both can cost money on paid calls.

## Tests

`go test ./...` runs against an in-process fake and needs no key.

The live tests call a real server and spend real credits. They are skipped unless both variables are set:

```
PLEXON_BASE_URL=https://server.plexon.ai PLEXON_COMPANY_KEY=plx_c_... go test -run Live -v -timeout 30m
```

Add `PLEXON_LIVE_MEDIA=1` to also make one picture, one clip and one song (about one dollar in credits), `PLEXON_LIVE_MONEY=1` to move one dollar from the reserve to the pool and one to an account, and to test desktop access (it reads every desktop access route; only when your company's switch is off does it also change every setting and put it back, and `PLEXON_LIVE_GROUP` then names a group whose amount is changed too; with the switch on it changes nothing), and `PLEXON_LIVE_WEB=1` to run a search turn, a link read, a turn without web tools and one request the server refuses, then list the hosted tools and call `plexon_web_search` once and `plexon_read_url` once on one page (0.24 credits for the two tool calls, on top of the chat turns). `PLEXON_LIVE_STRUCTURED=1` runs one turn with a `ResponseFormat` and one with `ToolChoiceNone`; both fail against a server that does not serve them yet.

## License

MIT
