# plexon-go

A Go client for the [Plexon API](https://plexon.ai/api/), the pay as you go API a company uses to serve its own customers with Plexon's models.

It covers every route a key can call: chat (whole or streamed, with tools), pictures, clips, songs, speech, transcription, hosted tools, balances, and the company's money routes (pool, accounts, top ups, ledgers).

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

## The example

[`_examples/company-chat`](_examples/company-chat) is a small company server with a chat page for its customers: the browser talks to the Go server, the Go server holds the key and each customer's history and relays the reply as it is written.

```
PLEXON_COMPANY_KEY=plx_c_... go run ./_examples/company-chat
```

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
PLEXON_BASE_URL=https://server.plexon.ai PLEXON_COMPANY_KEY=plx_c_... go test -run Live -v
```

Add `PLEXON_LIVE_MEDIA=1` to also make one picture, one clip and one song (about one dollar in credits), and `PLEXON_LIVE_MONEY=1` to move one dollar from the reserve to the pool and one to an account.

## License

MIT
