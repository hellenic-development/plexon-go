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

## Reaching the web

```
go run ./_examples/company-chat -key plx_c_... -web
```

With `-web` every message holds all three of Plexon's tools: the food lookup (`plexon_nutrition`), the web search (`plexon_web_search`) and the page reader (`plexon_read_url`). The model picks by the question, and this server forwards each call it makes with `RunToolCall`, the same way as the food lookup. A search is done by a search service outside Plexon. Try these:

- "When was the latest Go released?" The model searches, usually reads one to three of the result pages, then answers and names each page it used with its address.
- "How many calories in a cinnamon bun?" The model uses the food lookup and nothing on the web.
- A message with two or three links, such as "Compare https://example.com/a and https://example.com/b". The model reads all of them in one call to the page reader.
- "Hi, thanks for your help." The model answers in words and calls no tool.

The page shows a short sentence for each step, such as `Searching the web for "..."`, `Reading go.dev` or `Reading 3 pages`, and lists the pages the tools found under the reply, after a reload too. Each page in that list shows the host its link goes to, beside the name the page gives itself. This server runs only a tool the turn offered: a call to a tool it did not send is answered "The tool is not available right now." and never reaches Plexon.

What it costs: a search that returned results costs 0.12 credits, and a read costs 0.12 credits for each page it returned. An empty search, a page that could not be read, and a call Plexon refused or could not run cost nothing. A search that found only weak matches and a page too large to hand on are charged all the same, and so are the pages a read had finished before it failed as a whole. A call that is cut short still runs to its end on Plexon and is charged for what it found: when a customer presses Stop during a search or a read, that search or read is still paid for.

Then come the calls to the model: a searched answer took two to four of them in our runs, about 0.5 to 1.0 credits with the tool calls. This example keeps tool results in the history, so a page's text is input to every later call of the conversation that still carries it, about one token for every two characters. That is why the page reader takes `max_chars`. This example passes the model's call on as it is. A real server may lower `max_chars` before it forwards the call.

When Plexon refuses a tool because too much is running at once, the model is told the tool is not available and answers the customer in words. When no credits are left, the next call to the model is refused too, the turn leaves no trace, and the customer reads the shop's sentence: "The assistant is not available right now. Call the shop on 555 0142."

Without `-web` the web search and the page reader are left out of every call, and the page shows no switches. A `web` field sent to `/api/chat` anyway is ignored.

### Search in one call

With `-web` the composer also shows two switches. They start off, and each message is sent with them as they are set:

- **Search in one call**: the message goes with `WebTools` (search and link reading) and no `Tools`. The model searches and reads links inside that one call, so the same question cost about 0.2 to 0.3 credits in our runs. The food lookup is not there for that message, because Plexon refuses web tools sent together with tools. Link reading here is reliable for one link per message, where the page reader takes every link it is given.
- **Deep search**: several searches, and the model opens the pages it finds and looks for text in them. It reads more tokens than a plain search, since every result and opened page is input, and takes longer: 6 to 41 seconds when measured. It needs Search in one call.

On this path the reply carries numbered sources. A source is numbered at its first citation, so the marks in a reply read 1, 2, 3 in order. Under the reply the page lists the cited sources by those numbers, and folds the other pages the search found below them, under "N more results". A reply that cites nothing, as a reply to a read link often does, lists the pages found: the first five, and the rest folded the same way. When the model that answered runs no web tools, the reply still comes and the page says the web was not available for it, after a reload too.

A one-call turn sends the conversation as words alone: no tool results, and an answer that called a tool keeps only its words. With the tool calls in its history a one-call turn searched in 7 of 20 tries; as words alone it searched in 10 of 10. The conversation itself keeps everything, since a later turn with the tools needs it.

Words alone cannot show that an earlier reply came from a search. We measured five conversations: a one-call answer, then "Are you sure about that date? Where did it come from?" with the switch off. The model searched again and confirmed in 5 of 5, and in 4 of them it also said its first answer came from memory or went out without opening the page. So once a one-call turn was served the web, every later turn that can reach the web ends its role with this line, until the conversation is reset: "Earlier replies in this conversation may have come from a web search that this history does not show. They stand: do not say they came from memory or went unchecked. When the customer asks you to check one, search again." A customer who asks "are you sure?" still costs a second search.

Results and pages are text from the web and may say anything. The page only links to an address and never loads it, and every reply is cleaned before it is shown.

Plexon caches a call with web tools apart from a call without, so a conversation that switches back and forth pays for its whole prompt at each switch.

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
- The tool loop in `chat`: the assistant is offered the tools Plexon runs: `plexon_nutrition`, a food lookup, and with `-web` also `plexon_web_search` and `plexon_read_url`. Ask "How many calories in a cinnamon bun?" and the model answers with a tool call in place of text. This server forwards the call with `RunToolCall`, adds the result to the history and calls the model again, up to three times in a turn. The food lookup is free; a search or a page read is charged, and so is each extra call to the model. `toolStep` words a web tool's call for the page, and `toolPages` reads the pages out of its answer for the list under the reply.
- The one-call turn in `chat`: with Search in one call on, the request carries `WebTools` and no `Tools`. Each step on the web (`ChatWebTool`) becomes a short sentence for the page, such as `Searching the web for "..."` or `Reading go.dev`. `citer` keeps the pages the turn found, gives a page its number at its first `ChatCitation`, passes on only plain `http` and `https` addresses (one that carries a user name or password is dropped), and turns each citation into a mark at the end of the text written so far. The model's history keeps the reply as plain text; the marks and sources are kept beside it, so a reloaded page shows the reply as it was. An address from a search result is as untrusted as the reply: the page links to it and never loads it.
- `customerMessage`: Plexon's error text is for developers and mentions credits and keys. A customer gets one of four sentences chosen by the error's key, and the real error goes to the log.
- [`static/app.js`](static/app.js): reads the stream with `fetch`, since `EventSource` cannot send a POST.
- `renderMarkdown` in `app.js`: a reply is Markdown, and the page renders it (tables, lists, headings, code) with two libraries kept in [`static/vendor`](static/vendor): [marked](https://github.com/markedjs/marked) 18.3.0 parses and [DOMPurify](https://github.com/cure53/DOMPurify) 3.5.0 cleans the result. Do not drop the cleaning step. A model repeats what customers write and what tools return, so its reply is untrusted input. Pictures in a reply are shown as links, because a picture makes the browser fetch an address the model chose.

## What a real one changes

- **The login.** This example gives each browser a random id in a cookie and uses it as the handle. A real company uses its own customer id, so the same person is the same Plexon account on every device and shows up under one name in the usage history.
- **The storage.** Conversations live in a map and are gone on restart. Use your database, and decide how long a conversation may grow: every turn sends all of it, and a very long one ends with `context_window_exceeded`.
- **The developer panel.** The page shows the cost of the last turn and the credits left. That is for whoever reads this example. Take it out.
- **Pictures.** The page shrinks a photo to 1568 pixels on its long side before sending it, and this server takes at most three per message of 5 MB each. A picture stays in the history, so every later turn of that conversation sends it again and pays its input tokens again. A long-lived product would drop old pictures from the history, or keep the model's description in their place.
- **Tools of your own.** The same loop runs your tools: add a `plexon.Tool` to the request, and when the model calls it, run your code and add `plexon.ToolResult(call, text)` to the history in place of `RunToolCall`.
- **Limits of your own.** Plexon sets no spending cap per account. If one customer must not use the whole pool, count their turns here. One answer of the model can ask for several searches and reads, and each is charged, so a real server also counts those, per turn or per customer.
