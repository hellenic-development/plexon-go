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

A flag wins over its variable. On a real server prefer the variable for the key: a command line shows in the process list and in shell history.

![The help desk page after three turns](screenshot.png)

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
