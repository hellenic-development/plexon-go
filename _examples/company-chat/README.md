# company-chat

A company's own server in front of the Plexon API, with a chat page for the company's customers. The company here is a made-up bakery, Crumb & Kettle.

```
go run ./_examples/company-chat -key plx_c_...
```

Open http://localhost:8090.

| Flag | Default | Environment variable |
|---|---|---|
| `-key` | none, required | `PLEXON_COMPANY_KEY` |
| `-addr` | `localhost:8090` | `ADDR` |
| `-server` | `https://server.plexon.ai` | `PLEXON_BASE_URL` |
| `-web` | off | none |

A flag wins over its variable. On a real server prefer the variable for the key: a command line shows in the process list and in shell history.

![The help desk page after three turns](screenshot.png)

## Searching the web

```
go run ./_examples/company-chat -key plx_c_... -web
```

With `-web` the composer shows three switches. They start off, and each message is sent with them as they are set:

- **Search the web**: the model may run a search, done by a search service outside Plexon, and answers with numbered sources. A plain search adds about two seconds, and its results are added to the turn's input tokens.
- **Read links**: the model may read the links in the message. One link per message is read reliably. With several links in one message only some are read, and the sources under the reply say which.
- **Deep search**: several searches, and the model opens the pages it finds and looks for text in them. It reads more tokens than a plain search, since every result and opened page is input, and takes longer: 6 to 41 seconds when measured. It needs Search the web.

The model decides whether to use what it was given. A search answer is usually cited, not always. When the model that answered runs no web tools, the reply still comes and the page says the web was not available for it, after a reload too.

A source is numbered at its first citation, so the marks in a reply read 1, 2, 3 in order. Under the reply the page lists the cited sources by those numbers, and folds the other pages the search found below them, under "N more results". A reply that cites nothing, as a reply to a read link often does, lists the pages found: the first five, and the rest folded the same way.

A message sent with any switch on goes without Plexon's tools, so the nutrition lookup is not there for it: Plexon refuses web tools sent together with tools. Its role says what that turn can and cannot do, built from the switches, and a message with every switch off is told it cannot search on this turn and that the customer can switch Search the web on. Without these lines a model asked for something its turn cannot do tends to answer with the text of a tool call in place of words, so every role that can meet that also says never to write one. Pictures and picture links work the same on both kinds of turn.

A web turn sends the conversation as words alone: no tool results, and an answer that called a tool keeps only its words. With the tool calls in its history a web turn searched less often and sometimes answered with tool-call text. The conversation itself keeps everything, since a later turn with the nutrition lookup needs it.

The history the model reads is plain text, so a later turn without the search cannot tell that an earlier reply came from one, and asked about it, it tended to take that reply back. Once a conversation has had a web turn, every turn without the search is told that earlier replies may have used a search and that they stand.

Plexon caches a call with web tools apart from a call without, so a conversation that switches back and forth pays for its whole prompt at each switch. Without `-web` the page shows no switches, and a `web` field sent to `/api/chat` anyway is ignored.

## Who talks to whom

```
browser  ──>  this Go server  ──>  Plexon
 (page)       (key, history)       (models)
```

The browser only knows this server. It sends a message and reads the reply as it is written.

This server holds the company key, decides who the visitor is, keeps each conversation, and calls Plexon with all of it. Plexon's model routes accept no calls from a browser, so this middle step is not optional: a company key in a page would be a key anyone can copy.

## What to read

- [`main.go`](main.go), `chat`: one turn. It adds the message to the history, opens a stream to Plexon, relays each piece of text, and keeps the reply only when the stream ended well.
- `userMessage`: a message with a picture. The model cannot open a link it reads as text, so words alone are not enough. An attached picture goes to the model as a picture part (a data URI). A picture link written in the message is downloaded by this server (`fetchPublicPicture`) and sent the same way. The API also takes the link itself and lets the model's side fetch it, but many sites refuse that fetch and the turn then fails with `provider_rejected`. The download is limited to public https addresses, so a link cannot be used to read this server's own network. Add a photo of a plate and ask for its macros: the model names what it sees and looks each food up.
- The tool loop in `chat`: the assistant is offered the tools Plexon runs (`plexon_nutrition`, a food lookup). Ask "How many calories in a cinnamon bun?" and the model answers with a tool call in place of text. This server forwards the call with `RunToolCall`, adds the result to the history and calls the model again, up to three times in a turn. The tool call is free; each extra call to the model is charged.
- The web turn in `chat`: with `-web` and a switch on, the request carries `WebTools` and no `Tools`. Each step on the web (`ChatWebTool`) becomes a short sentence for the page, such as `Searching the web for "..."` or `Reading go.dev`. `citer` keeps the pages the turn found, gives a page its number at its first `ChatCitation`, passes on only plain `http` and `https` addresses (one that carries a user name or password is dropped), and turns each citation into a mark at the end of the text written so far. The model's history keeps the reply as plain text; the marks and sources are kept beside it, so a reloaded page shows the reply as it was. An address from a search result is as untrusted as the reply: the page links to it and never loads it.
- `customerMessage`: Plexon's error text is for developers and mentions credits and keys. A customer gets one of four sentences chosen by the error's key, and the real error goes to the log.
- [`static/app.js`](static/app.js): reads the stream with `fetch`, since `EventSource` cannot send a POST.
- `renderMarkdown` in `app.js`: a reply is Markdown, and the page renders it (tables, lists, headings, code) with two libraries kept in [`static/vendor`](static/vendor): [marked](https://github.com/markedjs/marked) 18.3.0 parses and [DOMPurify](https://github.com/cure53/DOMPurify) 3.5.0 cleans the result. Do not drop the cleaning step. A model repeats what customers write and what tools return, so its reply is untrusted input. Pictures in a reply are shown as links, because a picture makes the browser fetch an address the model chose.

## What a real one changes

- **The login.** This example gives each browser a random id in a cookie and uses it as the handle. A real company uses its own customer id, so the same person is the same Plexon account on every device and shows up under one name in the usage history.
- **The storage.** Conversations live in a map and are gone on restart. Use your database, and decide how long a conversation may grow: every turn sends all of it, and a very long one ends with `context_window_exceeded`.
- **The developer panel.** The page shows the cost of the last turn and the credits left. That is for whoever reads this example. Take it out.
- **Pictures.** The page shrinks a photo to 1568 pixels on its long side before sending it, and this server takes at most three per message of 5 MB each. A picture stays in the history, so every later turn of that conversation sends it again and pays its input tokens again. A long-lived product would drop old pictures from the history, or keep the model's description in their place.
- **Tools of your own.** The same loop runs your tools: add a `plexon.Tool` to the request, and when the model calls it, run your code and add `plexon.ToolResult(call, text)` to the history in place of `RunToolCall`.
- **Limits of your own.** Plexon sets no spending cap per account. If one customer must not use the whole pool, count their turns here.
