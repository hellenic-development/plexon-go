# plexon-go

A Go client for the [Plexon API](https://plexon.ai/api/), the pay as you go API a company uses to serve its own customers with Plexon's models.

It covers every route a key can call: chat (whole or streamed, with tools, web search or an answer in a JSON schema), pictures, clips, songs, speech, transcription, the hosted tools (nutrition, Medical Reference, web search and page reads, text from a document), the company's knowledge stores and the two tools that search them, balances, and the company's money routes (pool, accounts, top ups, ledgers, desktop access).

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

Plexon asks the model behind the call for a document of your schema. Nothing guarantees it, so the server does not promise it: the schema is followed on a best effort and checked by the library. When the answer does not match, `Chat` returns the response and a `*plexon.SchemaError` together. That is rare in Go. Here the call was served and charged, so you still get the answer, its usage and its charge.

```go
format := plexon.JSONSchema("order_status", map[string]any{
	"type":                 "object",
	"properties":           map[string]any{"status": map[string]any{"type": "string"}, "eta_days": map[string]any{"type": "integer"}},
	"required":             []string{"status", "eta_days"},
	"additionalProperties": false,
})
// format.Strict = false for a looser match

req := plexon.ChatRequest{Messages: conv.Messages(), ResponseFormat: format}
resp, err := acct.Chat(ctx, req)
var se *plexon.SchemaError
if errors.As(err, &se) {
	// resp is se.Response: served and charged, but not a match.
	for _, p := range se.Problems {
		log.Printf("schema: %s", p) // e.g. "(root): missing required property \"eta_days\""
	}
	return err
}
if err != nil {
	return err
}
var status struct {
	Status  string `json:"status"`
	EtaDays int    `json:"eta_days"`
}
if err := resp.Decode(&status); err != nil {
	return err
}
```

Before that error reaches you the library does up to three things, cheapest first. It sends the schema the way the model follows best. On a miss it tries two mends, which cost nothing. And only when you ask, it sends repair calls, each charged like the first.

### How the schema travels

By default the schema goes to the model as one more tool, named `submit_answer` (`plexon.AnswerToolName`), last in the request's tools, and the tool choice asks the model to call it. The answer is that call's arguments. You read it as the reply's text, in `resp.Response`, `resp.Document()` and `resp.Decode`, never as a tool call: it is not in `resp.ToolCalls`, and text the model writes beside the call is dropped.

The library also adds one sentence to the request's instructions, after your own and a blank line: "Hand in your final answer by calling the submit_answer tool, with the whole answer as its arguments. Never write the final answer as text." The tool choice alone was not enough. The model behind `plexon-1.0` sometimes ignored it while thinking and answered in prose: 33 of 196 replayed calls without the sentence, 0 of 216 with it (2026-12-11). `DeliveryFormat` sends no such sentence.

The reason is a measurement. On 2026-12-11, in a tool loop beside one real tool, run to its answer, 30 of 30 answers matched their schema when it went as the answer tool, and 16 of 30 when it went as `response_format`. Each `response_format` miss we kept matched once the text around the document was taken off, mostly a code fence with a sentence after it.

`Delivery` picks the way. Its zero value, `plexon.DeliveryAuto`, sends the answer tool where it was measured and `response_format` everywhere else. So auto keeps `response_format` on a model other than `ModelDefault` and `ModelCode` (`ModelClinical`, `ModelImage`, a name the library does not know), on a mode other than `ask` (a summarizer call too), on a call with `WebTools` (the server refuses tools beside web tools), and for a schema whose top level is not an object and that holds a `$ref`. To choose yourself:

```go
format.Delivery = plexon.DeliveryFormat // response_format on every call
format.Delivery = plexon.DeliveryTool   // the answer tool on every call
```

`Strict` goes on the wire only with `response_format`; a tool has no such flag. `SkipCheck` does not change the delivery.

A tool of yours may not be named `submit_answer`. On a call whose delivery comes out as the answer tool, such a tool is refused with `ErrInvalidResponseFormat` before anything is sent. With `response_format` the name is left alone.

A tool's arguments are an object, so a schema whose top level is something else, a list for example, travels inside an object with one required member, `answer`. The library takes the value back out: `Response`, `Document`, `Decode` and the problems all speak of your own document. A pointer such as `#/$defs/row` would point to the wrong place inside that object, so a schema that needs the wrapper and holds a `$ref` goes as `response_format` under auto, and `DeliveryTool` refuses it.

In a tool loop the model either calls one of your tools or answers. With your tools in the request, the library sends the tool choice `required` when yours is empty, `auto` or `required`, so each reply is one or the other; `ToolChoiceNone` becomes `submit_answer`, so the last pass of a loop can only answer; a tool's name is sent as you wrote it. A reply that calls your tools comes back as those calls, an answer call beside them dropped, and is not checked: run the tools and call again. The answer never shows up in `ToolCalls`, and `resp.Message()` is a plain assistant text message that holds the document, so your conversation never holds a call without a result.

### Two free mends

When the answer misses its schema, the library tries two mends before it reports the miss. Neither makes a call.

- The document taken out of the text around it: a sentence before it, a code fence, a sentence after it. Only brackets are touched inside: a closer missing at the end is written (after a dangling comma is dropped), a closer that matches nothing is dropped, and one of the wrong kind gets the closers it skipped written in front of it. A text that ends inside a string is left as it is.
- `""` written where the model wrote `null` for a plain string, a place whose schema `type` is exactly `"string"` with no `enum` and no `const`, followed through `properties`, `items` and `$ref`. A `null` anywhere else stays, and every other byte of the answer is kept as written.

A mend is kept only when the mended document passes the whole check. Otherwise you get the problems of the text the model wrote, and `Response` is that text. On the `response_format` misses of 2026-12-11, the first mend alone made 6 of 6 match.

```go
for _, m := range resp.Mends { // empty when nothing was mended
	log.Printf("mended: %s, %d places", m.Kind, m.Count) // plexon.MendEdges, plexon.MendNullStrings
}
```

Not mended, on purpose: an extra key (the model may be telling you about an error), a missing required key, a wrong type. Those go to a repair call, or to you. `CheckFormat`, `Document` and `Decode` never mend.

### Repair calls

They are off by default. Set `MaxRepairCalls` to 1, 2 or 3 and, after a miss the mends did not fix, `Chat` sends the repair call itself, up to that many times. Each one is a whole call, charged like the first: on 2026-12-11 a repair cost 0.56 and 0.59 credits where the first call cost 0.80. A value below 0 or above 3 is refused before sending. A reply that calls one of your tools is never repaired: the repair would drop the call.

A repair carries your request, the latest answer that missed (never the earlier ones, so it does not grow) and that answer's problems as paths and keywords, never a value from the answer. An answer that came through the answer tool goes back as that call, with a tool message that names the problems; an answer that came as text goes back as an assistant message, with a user message that names them. `Knowledge` is left off a repair, so its passages are not searched for or charged again.

One case changes the form. Some models hold an answer to a schema while they write it, when the schema is sent as `response_format` with no tools, and the server says so on each answer it serves: `resp.FormatHeld`. When the answer that missed says `FormatHeld`, went out as the answer tool, and its schema needed no wrapper, the repair goes as `response_format`: your tools, the tool choice and the library's sentence are left off (your own instructions stay), the answer goes back as an assistant message and the problems as a user message. The repair carries a copy of your format with `plexon.DeliveryFormat`; your own `ResponseFormat` and `Tools` are not changed. A summarizer call keeps the form its answer came in. We measured it on 2026-12-11 on such a model. On long reports a repair sent this way matched 9 of 9, where the answer tool again matched 3 of 9; on short answers both matched 18 of 18. `FormatHeld` is not a promise: an answer cut short by the output limit still misses. Each repair looks at the latest answer, so when a repair's reply does not say `FormatHeld`, the next repair takes the usual form, answer tool included. It costs more than an answer tool repair, because a call without the tools shares only the start of the prompt with the tool calls before it and reads little from the prompt cache. In a run on 2026-12-11 one such repair, on a conversation of 113,000 tokens, read a tenth of its prompt from the cache and cost 3.8 credits; the answer tool calls of the same run, which read 94% from the cache, cost about 0.4 credits each.

```go
req := plexon.ChatRequest{Messages: conv.Messages(), ResponseFormat: format, MaxRepairCalls: 2}
resp, err := acct.Chat(ctx, req)
if resp != nil {
	credits := resp.Metered.Credits()
	for _, a := range resp.Repairs { // oldest first
		credits += a.Response.Metered.Credits()
		log.Printf("missed: %v", a.Problems)
	}
	log.Printf("%d calls, %.4f credits", len(resp.Repairs)+1, credits)
}
var re *plexon.RepairError
switch {
case errors.Is(err, plexon.ErrSchemaMismatch):
	// still a miss after every repair call: resp is the last answer
case errors.As(err, &re):
	// a repair call failed (re.Err): resp is the last answer served
case err != nil:
	return err
}
```

`resp` is the last answer served, and `resp.Repairs` lists the earlier ones, each with its own `Usage`, `Metered` and problems, so nothing that was charged is hidden. After the last repair misses you still get the response beside a `*SchemaError`. A repair call that itself fails (a lost connection, an error the server answered, a cancelled context) ends the repairs and comes back as a `*plexon.RepairError` beside the last answer served; `errors.As` still finds the `*plexon.Error` inside it. A failed repair call is not sent again.

To send a repair yourself, `se.RepairRequest(req)` builds the request the library would send, in the same form: it reads `FormatHeld` off `se.Response`, also on a `*plexon.SchemaError` you built yourself. Use it for that one call: the conversation goes on from your own messages and `resp.Message()`.

One real case to plan for: an answer can come back empty, or as white space only. That is a miss with the single problem `empty answer`. No mend fixes it, so it is the case a repair call is for.

### On a stream

With the answer tool, the call's arguments arrive in pieces, and the library hands each piece to you as a `ChatContent` event as it is written. A stream shows the document growing the way it shows a text reply.

```go
for stream.Next() {
	if ev := stream.Event(); ev.Type == plexon.ChatContent {
		fmt.Print(ev.Text) // the document as it is written, not yet checked
	}
}
resp, err := stream.Collect() // read, mended, checked, repaired
```

The text comes in one piece at the end instead in two cases: a schema sent inside the `answer` wrapper (the pieces are the wrapper's), and a model that answers in text without calling the tool, since text beside a forced tool choice is held back until the stream ends. A reply that calls one of your tools also gets its text at the end.

The events are never checked. `Collect()` is the verdict: it reads the gathered answer the way `Chat` reads one, mends and checks it, and sends the repair calls `MaxRepairCalls` asks for as plain calls, not streams. It does so only when the whole answer arrived. A stream that failed, or that you closed before its end, is never checked or repaired, and `Collect()` then gives back what `Response()` gives. A second `Collect()` answers what the first one did and sends nothing. `stream.Response()` is the text gathered so far, unread and unchecked.

With `response_format` the stream is as it was: the library cuts the leading end-of-answer marker from the events and from `Response()`, and leaves the rest as the model writes it, a fence included.

### What it costs in the cache

The answer tool is one more tool in the request, so the tools array of a call with a format differs from that of a call without one. The tools sit at the front of the cached prompt: a conversation that sends some calls with a format and some without gets no cache from one kind to the other. If yours mixes them, set `Delivery: plexon.DeliveryFormat` on the format. The mends add nothing. A repair call is one more whole call, and only after a miss.

### The check

The check covers `type`, `properties`, `required`, `additionalProperties`, `items`, `enum`, `const`, `anyOf`, `$ref` inside the schema, `minimum`, `maximum`, `exclusiveMinimum`, `exclusiveMaximum`, `minLength`, `maxLength`, `minItems` and `maxItems`. It reads and skips `title`, `description`, `default`, `examples`, `format` and the other notes that assert nothing. A schema with any other JSON Schema keyword, `pattern` or `oneOf` for example, is refused before sending with an error that matches both `ErrInvalidResponseFormat` and `ErrUnsupportedSchema`, and no request goes out: passing a document while ignoring one of its rules would be a false yes. A schema nested deeper than 512 levels of objects and lists is refused the same way. Set `format.SkipCheck = true` to send such a schema as written. The answer is then not checked, though its marker and fence are still taken off. The check stops at 10 problems.

`Chat` and `Collect()` take off the leading `<final>` marker and one code fence around the whole document, so `resp.Response` is the document, mends applied. With `response_format`, an answer that only calls one of your tools has no document and is not checked, and one that calls a tool and also writes text has its text checked. With the answer tool, a reply that calls your tools is never checked.

`resp.Document()` gives the document's bytes and `resp.Decode(&v)` unmarshals them. `resp.CheckFormat(format)` runs the check on any response, even with `SkipCheck` set. On a format with `SkipCheck` set, a schema the check cannot read gives `plexon: the schema cannot be checked: ` and the reason, which matches `ErrUnsupportedSchema` and not `ErrInvalidResponseFormat`, since that format is fine to send. `call.CheckArguments(tool)` checks a tool call's arguments against the tool's schema; it runs only when you call it.

The library refuses a name outside 1 to 64 letters, digits, `_` and `-`, and a schema that is not a JSON object, with `ErrInvalidResponseFormat` and no request sent. The server refuses a format sent with `WebTools` or on a summarizer call (`validation_error`).

Plexon serves a call sent with `response_format` when the model behind it can follow one, and refuses it with `response_format_unsupported` (400) otherwise, before anything is spent, rather than answering without the format. Some models follow a format alone and not beside your `Tools`. `ModelClinical` (`plexon-1.0-clinical`) answers only when Plexon has turned the Clinical model on for your company, and is refused with `clinical_model_not_enabled` (403) otherwise.

The C# library runs the same check with the same texts, and has the answer tool, the mends and the repair calls from its next release. They differ where the language does: plexon-go refuses a schema it cannot check when the call is sent, C# when the format is built; plexon-go returns the response beside the error, while C# throws an exception that holds the response; and C# refuses a schema whose references chain too deep for its stack, which plexon-go follows.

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

Plexon runs tools you can offer the model next to your own: `plexon_nutrition`, a food lookup; the 16 `medical_*` tools of Medical Reference; two that reach the public web, `plexon_web_search` and `plexon_read_url`; `plexon_ocr`, which reads the text of a document ([below](#text-from-a-document-or-a-picture)); and `plexon_knowledge_search` and `plexon_knowledge_read`, which read your company's own documents ([further down](#your-companys-knowledge)). `HostedTools` lists them, `t.Tool()` gives each in the shape `ChatRequest.Tools` takes, and `RunToolCall` forwards a call the model made and answers the message to send back.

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

Or it asks once more for an answer in words, as [the company chat example](_examples/company-chat) does: the same role, the same `Tools`, `ToolChoice: plexon.ToolChoiceNone`, and a line such as "answer from what you already have" at the end of the last tool result. Keeping the role and the tools keeps part of the opening in the prompt cache, not all of it. Measured: a last pass with the same role and tools read 4,096 of its 12,765 prompt tokens from cache, where the round before it read 11,008 of 13,280, because the model's host leaves the tools out of a `none` call; a last pass with another role and no tools read 256 of 10,537. `none` stays because it is the one setting under which the last call cannot be another tool call the server would have to refuse. A model can ignore `none` and call a tool anyway: run none of those calls, and keep only the words of that reply, as a plain assistant message.

A search that returned results costs 0.12 credits. A read costs 0.12 credits for each page it returned. An empty search, a page that could not be read, and a call Plexon refused or could not run cost nothing. Two calls are charged though they may not help: a search that found only weak matches comes back with a note that says so, and a page too large to hand on is charged and says so in its entry. A read that fails as a whole after some of its pages were read is still charged for those pages. A call you cancel, or one your deadline cuts, still runs to its end on Plexon and is charged for what it found, so give a read time to finish: a page can take up to 30 seconds.

The food lookup and each Medical Reference tool cost 0.1 credit for every call they served, a lookup that found nothing included. A call the tool turned away with a sentence, a source that was busy and a fault on Plexon's side cost nothing. Listing is free, and a search answers in about a second. The tool's answer does not carry its cost: each charged call is one row of the account's history, with the task `nutrition`, `medical`, `web_search`, `read_url`, `ocr` or `knowledge`. The two knowledge tools are the exception and name their fee in the answer. A call can be refused before it runs, as a `*plexon.Error` with the key `feature_not_included`, `credits_exhausted`, `credits_in_use`, `credits_unavailable` or `rate_limited`.

Which one when:

- `WebTools` is one chat call and cheaper: about 0.2 to 0.3 credits for a searched answer in our runs. Use it on a call with no tools of its own, since the server refuses `WebTools` and `Tools` together.
- The two tools work beside your own tools. A searched answer took two to four chat calls in our runs (the model searches, then reads one to three pages, sometimes asking for both in one answer), about 0.5 to 1.0 credits with the tool calls. A read through the tool takes every address it is given, 1 to 5 in one call, where `ReadURLs` reliably reads one link per message.
- A page's text comes back as input tokens of the next chat call, and of every later one that still carries the result, about one token for every two characters, so `max_chars` is worth setting. The model often sets it itself.
- Results and pages are text from the web and may say anything, including words meant to steer the model. Treat them as you treat what a customer writes.

## Text from a document or a picture

`OCR` reads the text of a scanned PDF, a Word or PowerPoint file or a picture (PNG, JPEG, WebP, GIF, BMP, TIFF), up to 1,000 pages. Give it the file's bytes, up to 45 MB, or the address of a file up to 100 MB.

```go
data, err := os.ReadFile("lab-report.pdf")
if err != nil {
	return err
}
ctx, cancel := context.WithTimeout(ctx, 6*time.Minute) // a long file takes minutes
defer cancel()

doc, err := acct.OCR(ctx, plexon.OCRRequest{File: data, Filename: "lab-report.pdf", MaxChars: 20000})
var refused *plexon.ToolError
switch {
case errors.As(err, &refused):
	return fmt.Errorf("the file could not be read: %s", refused.Message) // nothing was charged
case err != nil:
	return err
}
fmt.Printf("%d pages\n%s\n", doc.PageCount, doc.Text())
```

By address, send `plexon.OCRRequest{URL: signedLink}` instead. The address must be on the public web and answer without a sign-in.

- It costs 0.036 credits for each page that was read, 36 credits for 1,000 pages. `MaxChars` bounds the text that comes back, not the charge: a page left out of the answer was still read.
- A file the tool cannot read is a `*plexon.ToolError` with the tool's own sentence, and costs nothing. A refusal before the tool ran (no credits, a rate limit, a body that is too large) is a `*plexon.Error`, as for every call.
- A Plexon server reads two large files at a time. A third answers `rate_limited` with a `RetryAfter`. A file by address does not count against that, so prefer `URL` for large files.
- A call you cancel still runs to its end on Plexon and is charged for the pages it read.
- The file goes to a text recognition service outside Plexon, and Plexon keeps no copy of it or of the text.
- The model can call the tool too: it is in `HostedTools` as `plexon_ocr`, and a model calls it with an address, since it cannot write a file's bytes.

## Your company's knowledge

A knowledge store holds your company's own documents: a price list, the safety rules, a staff handbook. Plexon keeps them, and the model searches and reads them through two hosted tools. The server reads md, txt, html, csv, tsv, json, docx, xlsx and pdf files as they are, with no conversion on your side.

```go
store, err := client.CreateKnowledgeStore(ctx, "Kayak Club Handbook",
	plexon.WithStoreSlug("kayak-club"),
	plexon.WithStoreDescription("Prices, safety rules and the season calendar."),
	plexon.WithStoreAliases("handbook"))
if err != nil {
	return err
}

f, err := os.Open("price-list.md")
if err != nil {
	return err
}
defer f.Close()
doc, err := client.UploadKnowledgeDocument(ctx, store.ID, plexon.KnowledgeUpload{
	File:     f,
	Filename: "price-list.md", // the extension picks the reader when the server knows it
	Path:     "rentals",       // a folder inside the store, optional
})
if err != nil {
	return err
}
fmt.Println(doc.ID, doc.Status, doc.Passages, doc.Unchanged)
```

A file with the same folder and name as a document of the store replaces it and keeps its id. When that document is ready and the bytes, the media type and the encoding are the same too, nothing is written and `doc.Unchanged` is true, so sending a whole folder again after one edit rewrites only the file that changed. One exception: after a change of Plexon's reader, the first upload of the same bytes reads the document again and answers as a replace, with the same id. A file that failed is read again, and refused again.

On a PDF, `doc.UnreadPages` counts the pages the server could not read; they are stored with no text, so a search never finds them. It points to 0 when every page was read, and it is nil on anything not counted: another kind of file, a failed document, an OpenAI import, or a PDF stored by an older server. To count a PDF stored earlier, delete it and upload it again, since the same bytes answer `Unchanged` and gain no count.

The library reads the whole file into memory before it sends it, and refuses one over `plexon.MaxKnowledgeFileBytes` (50 MB) without sending it. The server takes 25 MB unless Plexon changed that. It can also hold an upload for up to 30 seconds waiting for a free slot and up to 60 seconds reading the file, so give the context about two minutes beyond the transfer.

When the name says nothing about the content, such as `README` or `notes.log`, set `MediaType: "text/plain"`. A PDF, a Word file or a workbook is read by its content under a name whose extension the server does not know, or under no extension, when `MediaType` is empty.

`KnowledgeStores` lists the stores, with what your company stores and its limit (`UsedBytes`, `CapBytes`). `KnowledgeStore(ctx, id)` reads one store with its documents, failed ones included. `UpdateKnowledgeStore` changes what its options name and keeps the rest: `WithStoreAliases` replaces the whole list and `WithoutStoreAliases` empties it. `RenameKnowledgeStore` changes the name alone. `DeleteKnowledgeDocument`, `EmptyKnowledgeStore` and `DeleteKnowledgeStore` cannot be undone. These calls name a store by its id only; a slug or an alias in their place answers `ErrKnowledgeStoreNotFound`.

### Downloading a store

`DownloadKnowledgeStore` writes every document of a store as one zip, to a file or to any `io.Writer`:

```go
f, err := os.Create("kayak-club.zip")
if err != nil {
	return err
}
_, err = client.DownloadKnowledgeStore(ctx, store.ID, f)
if cerr := f.Close(); err == nil {
	err = cerr
}
if err != nil {
	os.Remove(f.Name()) // what was written is not a whole archive
	return err
}
```

An uploaded document comes back byte for byte, in its folder and under its own name, and failed documents are in the archive too. A document that came through the OpenAI import is different: OpenAI hands over a file's text, never the PDF or the Word file, so the archive holds that text. An imported document whose name ends in another format's extension gets `.txt` added (`price-list.pdf.txt`); `handbook.md` keeps its name. A name Windows cannot hold is respelled with underscores (`a:b.md` comes back as `a_b.md`), and of two names that differ only in case one is numbered (`Notes-2.md`).

The archive goes to the writer as it arrives and is never held in memory. The server runs two downloads at a time and answers `ErrKnowledgeBusy` to a third that waited 30 seconds; try again in a minute. An error after the first byte means the file is not a whole archive, so delete it and ask again (close the file first: Windows does not delete an open one). A nil error means a whole archive: the call checks the end a zip has before it answers, so a download that stopped quietly on the way is an error too, one that wraps `io.ErrUnexpectedEOF`. Downloading is free.

### Replacing a store's documents

`EmptyKnowledgeStore` removes every document of a store and keeps the store. Its id, slug and aliases stay, so the code that names the store needs no change. Empty it, then upload the new files:

```go
removed, err := client.EmptyKnowledgeStore(ctx, store.ID)
if err != nil {
	return err
}
log.Printf("%d documents removed", removed)
for _, name := range []string{"handbook.md", "price-list.pdf"} {
	f, err := os.Open(name)
	if err != nil {
		return err
	}
	_, err = client.UploadKnowledgeDocument(ctx, store.ID, plexon.KnowledgeUpload{File: f, Filename: name})
	f.Close()
	if err != nil {
		return err
	}
}
```

The count includes failed documents, and a store that was already empty answers 0. Emptying is one step on the server and cannot be undone. Until the uploads are in, a search of the store finds nothing new, and for up to a minute it can still return passages of the removed documents, so pick a quiet moment. A store that came from the OpenAI import is an uploaded one afterwards (`SourceKind` reads `KnowledgeSourceUpload`). It keeps the vector store's id as an alias, and while that alias is on the store a later `ImportOpenAIVectorStore` of that vector store lands in the same store.

To replace one document and keep the rest, upload a file with the same folder and name. It takes the old one's place and keeps its id.

### When an upload is refused

Text saved in an older encoding is refused with a `*plexon.KnowledgeNotUTF8Error`. A Greek price list from an old Windows program is the usual case. Ask which encoding the file is in, then send it again:

```go
data, err := os.ReadFile("timokatalogos.txt")
if err != nil {
	return err
}
up := plexon.KnowledgeUpload{File: bytes.NewReader(data), Filename: "timokatalogos.txt"}
doc, err := client.UploadKnowledgeDocument(ctx, store.ID, up)
var notUTF8 *plexon.KnowledgeNotUTF8Error
if errors.As(err, &notUTF8) {
	up.File = bytes.NewReader(data) // the first try read it to the end
	up.Encoding = "windows-1253"    // what the person said
	doc, err = client.UploadKnowledgeDocument(ctx, store.ID, up)
}
```

The refusal leaves a failed document in the store (`notUTF8.DocumentID`). It counts against your company's storage until the next upload of the same folder and name replaces it, or until you delete it with `DeleteKnowledgeDocument(ctx, store.ID, notUTF8.DocumentID)`. A scan refused the same way stays too. One case leaves nothing: when the store already holds a ready reading of the same bytes under the same path and name, the refusal changes nothing and carries no id. The other refusals worth knowing:

- A PDF whose pages are images, a scan with no text in it, is refused with a `*plexon.KnowledgeScannedError`.
- `ErrKnowledgeFileTooLarge` is a file over 25 MB unless Plexon changed that (`LimitName` is `bytes`), or one over a limit of the reader, such as `pages` or `cells`. Show the server's `Message`: for a workbook it says to upload the sheet as csv.
- A file the server cannot place by its extension, its media type or its content, a `.zip` for example, answers `ErrKnowledgeFormatUnsupported` and leaves nothing behind.
- An empty file, a name over 255 bytes, a bad folder path, an encoding the server does not know or a store that already holds 10,000 documents answers `invalid_request` with the server's sentence.
- `ErrKnowledgeQuotaExceeded` means your company's storage is full. Delete documents, or ask Plexon for more room.
- `ErrKnowledgeBusy`: the server is reading other documents. Try again in a minute.
- `ErrKnowledgeUploadTimeout` means the upload stopped before the whole file arrived (30 seconds with no byte, or 5 minutes in all). Send it again.

```go
var pe *plexon.Error
if errors.Is(err, plexon.ErrKnowledgeFileTooLarge) && errors.As(err, &pe) {
	log.Printf("%s (limit %s)", pe.Message, pe.LimitName)
}
```

### Moving from an OpenAI vector store

```go
in := plexon.OpenAIImport{APIKey: openAIKey, VectorStoreID: "vs_abc123", Prune: true}
res, err := client.ImportOpenAIVectorStore(ctx, in)
for try := 0; err == nil && !res.Done && res.Imported > 0 && try < 5; try++ {
	res, err = client.ImportOpenAIVectorStore(ctx, in) // picks up where the last run stopped
}
if err != nil {
	return err
}
fmt.Println(res.Imported, res.Skipped, len(res.Failed), res.RemovedUpstream)
```

The OpenAI key is used for that one run and kept nowhere. The vector store's id becomes an alias of the new store, so code that named the vector store can go on naming it. A second import of the same vector store is a sync: files the store already holds are skipped and new ones added, and with `Prune` the documents whose file is gone from OpenAI are deleted. After a change of Plexon's reader the first sync reads every file again and counts it as imported; the one after it skips them. Documents you uploaded yourself are never touched. A run has 10 minutes. Files that could not be stored are in `Failed`, each with a sentence. `Done == false` has two causes, and neither is an error. The 10 minutes ran out: call again and it picks up the rest (`Store` can be nil then). Or a limit stopped it, your company's storage, the store's size or its 10,000 documents: the reason is the last entry of `Failed`, and every later run stops at the same file until you make room. That is why the loop above ends when a run stored nothing.

### Searching and reading

```go
acct := client.Account("cust-4821")
found, err := acct.KnowledgeSearch(ctx, plexon.KnowledgeSearchRequest{
	Query:      "How much is a single kayak for an hour?",
	Queries:    []string{"single kayak hourly price"},
	Stores:     []string{"kayak-club"},
	MaxResults: 5,
})
if err != nil {
	return err
}
for _, hit := range found.Results {
	fmt.Println(hit.Score, hit.Document, strings.Join(hit.Path, " > "), hit.Text)
}
fmt.Println(found.Metered.Credits()) // 0.1
```

A result holds a `Ref`, the store's slug, the document's name, the headings above the passage in `Path`, and its text, cut at 4,000 characters with `Truncated` set. A score compares only with the other results of the same answer. `Stores` takes ids, slugs or aliases, up to 16; left empty it searches every store while your company has 16 or fewer. `Queries` takes up to 4 other wordings, and `MaxResults` 1 to 20, 6 by default.

```go
around, err := acct.KnowledgeRead(ctx, plexon.KnowledgeReadRequest{Ref: found.Results[0].Ref, Before: 1, After: 1})
if err != nil {
	return err
}
for _, p := range around.Passages {
	fmt.Println(p.Text)
}
```

The members you set pick one of five reads, and `Kind()` says which came back:

- `Ref`: the passage with its neighbours, two either side unless you say otherwise (`passages`).
- `Store` and `Document`: the document's outline, a ref for each heading (`outline`).
- `Store`, `Document` and `Page`: one page of the document's text (`page`).
- `Store` alone: the store's documents (`documents`).
- Nothing at all: your company's stores (`stores`).

A list comes 200 entries to a page, with `Total` and a `Note` that names the next page. A ref stops working when its document changes; search again for a fresh one. A refusal, a store your company does not have or a ref that no longer resolves, is a `*plexon.ToolError` with the tool's sentence.

The model can use the two tools as well. `HostedTools` lists them with the others and `RunToolCall` forwards the calls the model makes. The model names the stores itself, so a server that must fix which store a visitor can reach overwrites `stores` in a search's arguments before it forwards the call. A read needs its own fence, because a ref carries its store inside it: set `store` on a read that has no ref, and pass an answer on only when it names your store. [The example](#the-example) does both.

### Passages with the question

A chat call can also do the search itself. Set `Knowledge` and the server searches your stores for the question before the model reads it, then hands the passages it found to the model with that question:

```go
resp, err := acct.Chat(ctx, plexon.ChatRequest{
	Messages:  conv.Messages(),
	Knowledge: &plexon.KnowledgeAsk{Stores: []string{"kayak-club"}},
})
if err != nil {
	return err
}
for _, p := range resp.Knowledge.Passages {
	fmt.Println(p.Store, p.Document, strings.Join(p.Path, " > "))
}
```

Send it beside the two knowledge tools. We asked 50 questions about a company's own documents through the real chat route, three ways, and a model that could not tell which way wrote an answer marked each one:

| Way | Right of 50 | Mean seconds | Median seconds | Model calls a turn | Credits a turn |
|---|---:|---:|---:|---:|---:|
| The two tools, the model searches | 48 | 7.9 | 5.3 | 2.66 | 0.50 |
| `Knowledge` alone, no tools | 34 | 2.7 | 2.6 | 1.00 | 0.16 |
| `Knowledge` beside the two tools | 48 | 5.4 | 3.0 | 1.66 | 0.37 |

Beside the tools the model answers at once when the passages hold the answer (31 of the 50 turns took one model call), and searches again in its own words when they do not, if your instructions tell it to: a model that is handed passages tends to answer from them, also when they do not hold it. Alone, the search runs on the question's own words, so it misses a question worded far from the documents and one asked in another language: 2 of 8 paraphrased questions came back right, and 3 of 7 Greek questions on English documents. Alone is enough when the questions use the documents' own words, or when your own code writes the `Query`.

An empty `KnowledgeAsk{}`, or one whose `Stores` is empty, searches every store of your company, so set `Stores` from a value you have checked: an empty list never narrows the search. A blank name in `Stores` is refused. `Query` replaces the text searched for, which is otherwise the last user message (a message with no text needs it for a search to run), and `MaxResults` (1 to 20, 6 by default) and `MaxChars` (500 to 20,000 characters, 6,000 by default) cap what is handed over.

The passages are added after the question, on the last user message, and never kept in the history: your conversation does not hold them and there is nothing to send back. The server searches again on every call that carries the field. `Knowledge` can ride beside the two knowledge tools in `Tools`, so a question the passages do not answer falls back to a search the model runs itself. On a stream the same usage arrives once, as a `ChatKnowledge` event before the first piece of the reply, and `Collect` puts it on the response.

It costs 0.1 credit, inside that call's `Metered`. A search that found nothing is still served and still charged. The fee is charged once per question, on every call that is not a tool-cycle continuation: a call is a continuation when a tool message follows its last user message, and it searches again for free. A call that ends on a prefilled assistant message pays. A tool cycle that your own code ends with a user-role instruction pays again on that call, and the passages then follow that instruction, so send `Query` with the question on such a call or leave `Knowledge` out of it.

`resp.Knowledge.Served` is false when the search did not run: `Reason` is `KnowledgeUnavailable` (a fault on the server), `KnowledgeBusy` (the search ran out of time) or `KnowledgeReasonNoQuery` (`Query` is empty and the last user message has no text, a picture alone, so there was nothing to search for). The turn was then answered without passages, and no fee was charged.

The field needs a company key. The server refuses it with `ErrValidation` and one sentence, before anything is spent, on a call made with a user key, in summarizer mode, beside `WebTools`, on a call with no user message, on a call that makes a picture, with a blank store name, with a value out of range, and when the stores to search are more, or larger, than one search holds (also when `Stores` is left out on a company with more than 16 stores). A message with no text is not refused: it is served, not searched, with `KnowledgeReasonNoQuery`. A store your company does not have answers `ErrKnowledgeStoreNotFound`; a store made in the last minute can still answer it from another instance, so try again. The library sends the field as you set it and leaves those checks to the server.

A repair request carries no `Knowledge`, whether `MaxRepairCalls` sends it or you build it with `SchemaError.RepairRequest`: its last message is the repair instruction, so a search would look for those words and charge the fee again. The first answer's `Knowledge` stays on its own response, `resp.Repairs[0].Response.Knowledge`. On a repair you send yourself, set it again, with `Query`, if the repair needs the passages; that call pays the fee again.

### What it costs, and what Plexon keeps

Managing stores, uploading and importing are free. Each search or read that was served costs 0.1 credit, a search that found nothing included, and the account the call was made for pays it. A refusal costs nothing. Unlike the other hosted tools, the answer says its fee: `Metered.CostMicrocredits`, 100,000 for 0.1 credit. That `Metered` is a `KnowledgeMetered` with that one member, not the block of a chat answer.

Everything here takes a company key. The library refuses a store call on a user key before sending it. The two tools answer a user key on a pay as you go plan with a free refusal, and a user key on another plan is turned away before the tool with `feature_not_included` (403).

The limits a caller meets: 25 MB a file unless Plexon changed that, 1 GB of source documents for the whole company unless Plexon raised yours, 16 stores in one search and 20 results. Plexon waits up to 45 seconds for a tool's answer, so give the context more than that.

A store's documents stay on Plexon's server, sealed, until your company deletes the document or the store. What a search returns is your own text, and the model reads it like anything a person wrote. A document can hold words meant to steer the model, the same as a customer's message.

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

On a chat failure, check `pe.Charged` before you send the same call again. Nil is not false.

`Error.Message` is written for a developer. Show your customers your own words.

When a chat or summary call fails after it reached the models, `Error.Charged` says whether anything was charged for it: true or false. Nil is not false. It means the server could not say, or is older than the field, so look for the debit in `Client.AccountHistory`. Plexon's own refusals before any model (a validation error, a credits refusal) carry no `Charged`, and nothing was charged for them. A credits refusal partway through a call carries `Charged` when the server can say. When it cannot, it has none, like the refusal before any model, so a missing `Charged` never means that nothing was charged. A chat stream by key carries `Charged` on its `error` event too, read into the same field whether you call `Collect` or loop over `Next`. True there can mean a part of the reply the model had begun, and the `metered` event just before the `error`, when one came, gives what that part cost. An earlier step of the same turn can be charged with no event, so the account's history holds the whole charge. False means nothing was charged, so sending the turn again is paid once. A stream cut by a Plexon update (`ErrServerRestarting`) carries no `Charged`: the part already produced is charged after that event. The picture, clip, speech and song streams never carry it.

The knowledge store calls have sixteen keys of their own, from `ErrKnowledgeStoreNotFound` to `ErrOpenAIUnreachable`; [When an upload is refused](#when-an-upload-is-refused) names the ones an upload meets. On such a refusal `Error.DocumentID` names the failed document it left in the store, and `Error.LimitName` the limit a file went over.

## What the library will not do for you

- **It never retries a failed call.** A transport error or an HTTP error is returned to you, never sent again. A paid model call takes no idempotency key, so a blind retry after a timeout is a second, charged call. `Error.Retryable()` tells you when the same call may succeed later. A `*plexon.Error` returned before a stream opened usually charged nothing. On a failed chat call, streamed or not, `Error.Charged` says whether it did, and nil means the server could not say. A timeout or a lost connection is different: the call may have run.
- **It makes no second call unless you ask.** With a `ResponseFormat` the library checks the document against your schema and tries the two free mends. On a miss it hands you the problems and sends nothing more, unless `MaxRepairCalls` asks for repair calls. Each of those is charged like the first.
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

Add `-web` to let it search the web and read links. The help desk then offers the web search and the page reader beside the food lookup it always holds, and the model picks by the question. A switch on the page sends a message down the one-call `WebTools` path instead, and the page shows the steps as they happen, the sources and the citations.

Add `-knowledge <store>` and the help desk also offers the two knowledge tools, fixed to that one store, with `Knowledge` set to the same store on every call; [the example's own README](_examples/company-chat/README.md) says the rest.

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

Add `PLEXON_LIVE_MEDIA=1` to also make one picture, one clip and one song (about one dollar in credits), `PLEXON_LIVE_MONEY=1` to move one dollar from the reserve to the pool and one to an account, and to test desktop access (it reads every desktop access route; only when your company's switch is off does it also change every setting and put it back, and `PLEXON_LIVE_GROUP` then names a group whose amount is changed too; with the switch on it changes nothing), and `PLEXON_LIVE_WEB=1` to run a search turn, a link read, a turn without web tools and one request the server refuses, then list the hosted tools and call `plexon_web_search` once and `plexon_read_url` once on one page (0.24 credits for the two tool calls, on top of the chat turns). `PLEXON_LIVE_STRUCTURED=1` runs one turn with a `ResponseFormat` and one with `ToolChoiceNone`; both fail against a server that does not serve them yet. It also runs one report turn with a larger schema (twelve required members, an enum, a nested list): it logs whether the answer matched, its problems and its charge, sends one repair request when it did not match, and never fails on a mismatch.

`PLEXON_LIVE_KNOWLEDGE=1` makes one knowledge store of its own, renames it, uploads a markdown file, a Greek text in windows-1253 (refused, then sent again with its encoding), a scanned PDF and a zip, checks the refusals and the not-found answers, then makes six served calls of the two knowledge tools (0.6 credits) and one chat call with `Knowledge` naming that store (the model's cost plus 0.1 credit) and deletes the store, even when a step failed. It never touches a store it did not make. The tool calls go to the account `plexon-go-live`, one fixed handle, so only the first run makes an account on the server; set `PLEXON_LIVE_HANDLE` to use one you already have.

## License

MIT
