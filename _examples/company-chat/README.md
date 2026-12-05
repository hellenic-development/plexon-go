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
| `-knowledge` | off | `PLEXON_KNOWLEDGE_STORE` |

A flag wins over its variable. On a real server prefer the variable for the key: a command line shows in the process list and in shell history.

![The help desk page after three turns](screenshot.png)

## Reaching the web

```
go run ./_examples/company-chat -key plx_c_... -web
```

With `-web` every message holds the food lookup (`plexon_nutrition`), the web search (`plexon_web_search`) and the page reader (`plexon_read_url`). That list is fixed in this server (`offers`): the food lookup always, the web pair with `-web`, the knowledge pair with `-knowledge`, and nothing else. Plexon lists more tools than these (medical lookups, text from a scan), and every tool in a request is input the model reads on every call, so a tool this help desk has no use for is never sent. The model picks by the question, and this server forwards each call it makes with `RunToolCall`, the same way as the food lookup. A search is done by a search service outside Plexon. Try these:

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

- **Search in one call**: the message goes with `WebTools` (search and link reading) and no `Tools`. The model searches and reads links inside that one call, so the same question cost about 0.2 to 0.3 credits in our runs. The food lookup is not there for that message, because Plexon refuses web tools sent together with tools. On a server started with `-knowledge` that message does not read the documents either. Link reading here is reliable for one link per message, where the page reader takes every link it is given.
- **Deep search**: several searches, and the model opens the pages it finds and looks for text in them. It reads more tokens than a plain search, since every result and opened page is input, and takes longer: 6 to 41 seconds when measured. It needs Search in one call.

On this path the reply carries numbered sources. A source is numbered at its first citation, so the marks in a reply read 1, 2, 3 in order. Under the reply the page lists the cited sources by those numbers, and folds the other pages the search found below them, under "N more results". A reply that cites nothing, as a reply to a read link often does, lists the pages found: the first five, and the rest folded the same way. When the model that answered runs no web tools, the reply still comes and the page says the web was not available for it, after a reload too.

A one-call turn sends the conversation as words alone: no tool results, and an answer that called a tool keeps only its words. With the tool calls in its history a one-call turn searched in 7 of 20 tries; as words alone it searched in 10 of 10. The conversation itself keeps everything, since a later turn with the tools needs it.

Words alone cannot show that an earlier reply came from a search. We measured five conversations: a one-call answer, then "Are you sure about that date? Where did it come from?" with the switch off. The model searched again and confirmed in 5 of 5, and in 4 of them it also said its first answer came from memory or went out without opening the page. So once a one-call turn was served the web, every later turn that can reach the web ends its role with this line, until the conversation is reset: "Earlier replies in this conversation may have come from a web search that this history does not show. They stand: do not say they came from memory or went unchecked. When the customer asks you to check one, search again." A customer who asks "are you sure?" still costs a second search.

Results and pages are text from the web and may say anything. The page only links to an address and never loads it, and every reply is cleaned before it is shown.

Plexon caches a call with web tools apart from a call without, so a conversation that switches back and forth pays for its whole prompt at each switch.

## Reading the company's documents

```
go run ./_examples/company-chat -key plx_c_... -knowledge kayak-club-handbook
```

With `-knowledge` the help desk also answers from one of your company's knowledge stores: documents you uploaded to Plexon, which it reads into passages. Every message then holds two more tools, `plexon_knowledge_search` and `plexon_knowledge_read`, and every call of the turn also sets `Knowledge` to that store (unless the message is a picture with no words, which has nothing to search for), so Plexon searches it for the customer's message and hands the passages it finds to the model with the message. The role tells the model to answer from those passages when they hold the answer, and to search the store with the tool when they do not, before it answers or says it does not know. It names the store by its name and tells the model to say which document an answer from the documents came from.

The field rides beside the tools because that is what measured best. On 50 questions it answered as many right as the tools alone (48) in about two thirds of the time, since the model answers at once when the passages hold the answer. Alone, with no tools, it answered 34, missing questions worded far from the documents or asked in another language. [Passages with the question](../../README.md#passages-with-the-question) has the numbers.

To get a store, create one and upload files with the library (`CreateKnowledgeStore`, then `UploadKnowledgeDocument` for each file), bring an OpenAI vector store across with `ImportOpenAIVectorStore`, or use the company panel on plexon.ai. Then start this server with the store's id, slug or one of its aliases, either as the flag or in the `PLEXON_KNOWLEDGE_STORE` variable (the flag wins). At startup the server lists the company's stores once, which is free, and keeps the one the value names. A value that names no store stops it with one sentence that says how many stores the company has. The server keeps the store's slug from that list, so restart the help desk after you change the store's slug: until then every read is dropped as if it came from another store, and still paid for. If the store is deleted while the help desk runs, every turn fails until it is restarted without it.

The page shows a short sentence for what the field found, `Read 3 passages from Kayak Club Handbook`, `Found no passage in Kayak Club Handbook for the question` or `Kayak Club Handbook could not be searched`, once a turn, before the answer. That search's answer names its passages and holds none of their text, so it adds nothing to the list under the reply. Then a sentence for each call of a tool, such as `Searching Kayak Club Handbook for "boat bookings"`, `Reading more of Kayak Club Handbook` or `Listing the documents in Kayak Club Handbook`. Under the reply it folds the passages the turn found into one list, "3 passages from Kayak Club Handbook": for each, the document and the headings above the passage, then its first 600 or so characters. A passage two calls found is listed once. The list comes back after a reload; a reset or a failed turn leaves none, and a stopped turn keeps what the customer saw.

The store is fixed by the flag, never by the model. This server rewrites every search to that one store, whatever stores the model named, and sends every read without a ref (a blank ref counts as none) with that store too, so a call with no arguments lists its documents and never the company's other stores. A ref from a search names its own passage, and a ref into another store of the same company would still be served, so a read whose answer does not name this store is dropped: the model reads "That passage is not among the documents this help desk reads." and the page gets nothing of it. The reason is simple. A customer writes the words the model reads, and the company may keep stores a customer must never see, such as staff rotas or supplier prices. Leaving the store to the model's arguments would let a customer ask for them.

The model reads each answer as JSON without its fee. When the tool refuses a call (a ref whose document changed, a page that does not exist) the model reads the tool's own sentence and can try again.

What it costs: 0.1 credit for each search or read that was served, a search that found nothing included, and nothing for a refusal. The field costs 0.1 credit once per question, inside the metered frame of the turn's first call, and nothing on the calls after a tool result; a search that could not run costs nothing. A dropped read from another store was served, so it is charged too. Then come the calls to the model around it: a turn that searches and answers is at least two of them. The "Last turn" line on the page adds the model calls, the field's fee (it is in their metered frames) and the knowledge searches and reads. The food lookup's fee and the web tools' fees are not in it. A passage stays in the history like any tool result, so its text is input to every later call of the conversation.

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
- The tool loop in `chat`: the assistant is offered the tools Plexon runs: `plexon_nutrition`, a food lookup, and with `-web` also `plexon_web_search` and `plexon_read_url`. Ask "How many calories in a cinnamon bun?" and the model answers with a tool call in place of text. This server forwards the call with `RunToolCall`, adds the result to the history and calls the model again, up to three times in a turn. After the third round of tool calls it asks once more with the same role and the same tools and `ToolChoice: plexon.ToolChoiceNone`, and the last tool result before that call ends with the line `No more lookups on this turn: answer from what you already have.` (`lastRoundNote`). Keeping the role and the tools keeps part of the opening in the prompt cache, not all of it. Measured: this last call read 4,096 of its 12,765 prompt tokens from cache, where the round before it read 11,008 of 13,280, because the model's host leaves the tools out of a `none` call; a last call with another role and no tools read 256 of 10,537. `none` stays because it is the one setting under which the last call cannot be another tool call the server would have to refuse. The line rides a tool result rather than a new user message, since a user message would be a new question to Plexon, charge the knowledge fee again and move the passages. A model may still call a tool in that last call. This server then runs none of the calls: words beside them are shown as the answer and kept as a plain message, and with no words the turn ends in the error line and leaves nothing in the history. So a turn that paid for its rounds can end without an answer when a model ignores `none`. Every tool here has a fee for a call it served: the food lookup costs 0.1 credit for each call it served, a search or a page read is priced as above, and each extra call to the model costs too. `toolStep` words a web tool's call for the page, and `toolPages` reads the pages out of its answer for the list under the reply.
- The one-call turn in `chat`: with Search in one call on, the request carries `WebTools` and no `Tools`. Each step on the web (`ChatWebTool`) becomes a short sentence for the page, such as `Searching the web for "..."` or `Reading go.dev`. `citer` keeps the pages the turn found, gives a page its number at its first `ChatCitation`, passes on only plain `http` and `https` addresses (one that carries a user name or password is dropped), and turns each citation into a mark at the end of the text written so far. The model's history keeps the reply as plain text; the marks and sources are kept beside it, so a reloaded page shows the reply as it was. An address from a search result is as untrusted as the reply: the page links to it and never loads it.
- `runKnowledge`: a call of a knowledge tool, run with `KnowledgeSearch` or `KnowledgeRead` in place of `RunToolCall`, so this server can fix the store before it is sent and check the store of the answer before the model reads it. `pickStore` finds the store at startup, and `knowledgeStep` words each call for the page. `inCallStep` words what the call's `Knowledge` field found.
- `customerMessage`: Plexon's error text is for developers and mentions credits and keys. A customer gets one of five sentences chosen by the error's key, and the real error goes to the log. A turn Plexon could not answer (`processing_failed`, or the stream's error frame with no kind) reads as one to try again in a few minutes.
- [`static/app.js`](static/app.js): reads the stream with `fetch`, since `EventSource` cannot send a POST.
- `renderMarkdown` in `app.js`: a reply is Markdown, and the page renders it (tables, lists, headings, code) with two libraries kept in [`static/vendor`](static/vendor): [marked](https://github.com/markedjs/marked) 18.3.0 parses and [DOMPurify](https://github.com/cure53/DOMPurify) 3.5.0 cleans the result. Do not drop the cleaning step. A model repeats what customers write and what tools return, so its reply is untrusted input. Pictures in a reply are shown as links, because a picture makes the browser fetch an address the model chose.

## What a real one changes

- **The login.** This example gives each browser a random id in a cookie and uses it as the handle. A real company uses its own customer id, so the same person is the same Plexon account on every device and shows up under one name in the usage history.
- **The storage.** Conversations live in a map and are gone on restart. Use your database, and decide how long a conversation may grow: every turn sends all of it, and a very long one ends with `context_window_exceeded`.
- **The developer panel.** The page shows the cost of the last turn and the credits left. That is for whoever reads this example. Take it out.
- **Pictures.** The page shrinks a photo to 1568 pixels on its long side before sending it, and this server takes at most three per message of 5 MB each. A picture stays in the history, so every later turn of that conversation sends it again and pays its input tokens again. A long-lived product would drop old pictures from the history, or keep the model's description in their place.
- **Tools of your own.** The same loop runs your tools: add a `plexon.Tool` to the request, and when the model calls it, run your code and add `plexon.ToolResult(call, text)` to the history in place of `RunToolCall`.
- **Limits of your own.** Plexon sets no spending cap per account. If one customer must not use the whole pool, count their turns here. One answer of the model can ask for several searches and reads, and each is charged, so a real server also counts those, per turn or per customer.
