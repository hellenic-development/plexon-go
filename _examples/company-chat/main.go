// Command company-chat is a company's own server in front of the Plexon API.
//
// Three parties take part. The customer's browser talks only to this server.
// This server holds the company key, knows who the customer is, keeps each
// conversation, and calls Plexon. Plexon never sees the browser, and the
// browser never sees the key.
//
//	go run ./_examples/company-chat -key plx_c_...
//
// Then open http://localhost:8090. Run it with -h for the other flags.
package main

import (
	"context"
	"crypto/rand"
	"embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log"
	"maps"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/hellenic-development/plexon-go"
)

//go:embed static
var staticFiles embed.FS

// The assistant's role and the shop's facts. The role replaces Plexon's
// built-in one; the facts are standing instructions that follow it.
//
// The role is built per turn by shopRole from these pieces, because it must
// say exactly what that call can do. A model told about an ability its call
// does not hold tends to write the call out as text in place of an answer,
// and one line saying what it cannot do stops that.
const (
	roleCommon = `You are the help desk assistant of Crumb & Kettle, a small neighbourhood bakery.
Call yourself the Crumb & Kettle assistant. Answer in short, friendly sentences. Write Markdown where it helps the reader: a table for figures side by side, a list for steps or items.
Use only the shop facts you were given. When you do not know something about the shop, say so and suggest calling the shop.`

	// rolePicture holds on every turn: picture links are downloaded here and
	// sent as pictures, with or without the web.
	rolePicture = `A link to a picture in the customer's message reaches you as that picture, so describe what you see and do not say you cannot open it.`

	// roleTools is for a turn that holds Plexon's food lookup.
	roleTools = `For a question about calories or nutrition, look the food up with the plexon_nutrition tool, and say that the figures are for a typical item, not the shop's own recipe.
When the customer sends a picture of food, name each food you can see in it with your estimate of its weight in grams, look those up with the plexon_nutrition tool, and say that weights read from a photo are estimates.
` + rolePicture + ` Any other link you cannot open: say so, and never guess what a link shows from its address.`

	// roleToolsNoSearch is for a turn with tools on a server that offers the
	// web: the customer can switch the search on, so the turn says it is off.
	roleToolsNoSearch = `You cannot search the web on this turn: when a question needs a search, say so in words, and say that the customer can switch on Search the web.`

	// roleLastRound is for the last round of the tool loop, which offers no
	// tools but keeps the role that names the food lookup.
	roleLastRound = `No tools are left on this turn: answer in words from what you have.`

	roleNoTools = `You have no tools on this turn: you cannot search the web, open a link or run a command. When a question needs one of those, say in words that you cannot do it here.`

	// roleNoToolsSearch follows roleNoTools on a server that offers the web:
	// the next message can switch the search on.
	roleNoToolsSearch = `When a question needs a search, say that the customer can switch on Search the web.`

	roleShopFirst = `Answer questions about the shop from the shop facts first.`
	roleBoth      = `When a question needs more, you may search the web, and you may read the links in the customer's message.`
	roleSearch    = `When a question needs more, you may search the web.`
	// roleNoRead follows roleSearch on a plain search. A deep search opens
	// pages, so it does not get this line.
	roleNoRead = `You cannot open a link directly here: when a question needs a link opened, say so in words, and say that the customer can switch on Read links.`
	roleRead   = `When a question needs more, you may read the links in the customer's message. You cannot search the web here: when a question needs a search, say so in words, and say that the customer can switch on Search the web.`
	roleSay    = `Say where each answer came from: the shop facts, or the page you found it on.`

	// roleEarlierWeb is for a turn without the search in a conversation that
	// had a web turn. The history is plain text, so the model cannot tell an
	// earlier reply came from a search, and asked about it without this line
	// it withdrew that reply in 10 of 10 tries; with it, it stood by it in 9.
	roleEarlierWeb = `Earlier replies in this conversation may have used a web search that is not available on this turn. They stand: do not withdraw or doubt them because you cannot search now.`

	roleNoCalls = `Never write a tool call or a command as text: when something cannot be done here, say so in a sentence.`

	shopFacts = `Shop facts:
- Crumb & Kettle, 12 Mill Lane. Phone 555 0142.
- Open Monday to Saturday, 7:00 to 18:00. Closed on Sunday.
- Sourdough is baked every morning and usually sells out by 14:00.
- Cakes to order need two days of notice and are collected at the shop. There is no delivery.
- Everything is made in a kitchen that handles nuts, milk, eggs and gluten.
- A loaf of sourdough costs 6.50, a cinnamon bun 3.20, a filter coffee 2.80.`
)

// scope is what one call to the model can do, for its role.
type scope struct {
	web   *plexon.WebTools // the call's web tools, nil when it uses none
	tools bool             // the turn carries Plexon's tools
	// lastRound is the last round of a turn with tools: this call offers
	// none.
	lastRound bool
	// webOffered is a server started with -web, where the customer can
	// switch the web on.
	webOffered bool
	// searchedBefore is a conversation that already had a web turn.
	searchedBefore bool
}

// shopRole answers the role of one call.
//
// A turn with tools on a server without -web gets the role this example has
// always sent, word for word, on every round but the last. A turn with
// neither tools nor the web (Plexon's tool list could not be read) once got
// that same role too, naming a tool its call did not hold; it now says it
// has none, on purpose.
func shopRole(c scope) string {
	var lines []string
	switch {
	case c.web != nil:
		lines = []string{roleCommon, roleShopFirst}
		switch {
		case c.web.Search && c.web.ReadURLs:
			lines = append(lines, roleBoth)
		case c.web.Search && c.web.Deep:
			lines = append(lines, roleSearch)
		case c.web.Search:
			lines = append(lines, roleSearch+" "+roleNoRead)
		default:
			lines = append(lines, roleRead)
		}
		lines = append(lines, roleSay, rolePicture)
	case c.tools:
		lines = []string{roleCommon, roleTools}
		if c.webOffered {
			lines = append(lines, roleToolsNoSearch)
		}
		if c.lastRound {
			lines = append(lines, roleLastRound)
		}
	default:
		lines = []string{roleCommon, roleNoTools}
		if c.webOffered {
			lines = append(lines, roleNoToolsSearch)
		}
		lines = append(lines, rolePicture)
	}
	if c.searchedBefore && (c.web == nil || !c.web.Search) {
		lines = append(lines, roleEarlierWeb)
	}
	// Today's tools turn never carried this line, and keeps without it.
	if c.web != nil || !c.tools || c.webOffered {
		lines = append(lines, roleNoCalls)
	}
	return strings.Join(lines, "\n")
}

const (
	cookieName    = "ck_session"
	sessionIdle   = 2 * time.Hour
	maxMessageLen = 2000
	// Pictures in one message, and the size of each after decoding. The
	// page shrinks a photo before it sends it, so these are a backstop.
	maxImages     = 3
	maxImageBytes = 5 << 20
	maxBodyBytes  = maxImages*maxImageBytes*4/3 + 64<<10
	// maxToolRounds is how many times one turn may go back to the model
	// with tool results. Each round is a charged call.
	maxToolRounds = 3
)

// session is one customer's visit: the handle Plexon knows the customer by
// and the conversation so far.
type session struct {
	handle   string
	conv     plexon.Conversation
	busy     atomic.Bool
	lastSeen atomic.Int64

	// views holds, by the reply's place in conv, what the page needs to
	// show a reply that used the web again. The model never reads it: its
	// history stays plain text. Only a turn writes it, under busy, the same
	// as conv; mu is for /api/history, which reads it while a turn runs.
	mu    sync.Mutex
	views map[int]view

	// searched is set once a reply from a web turn is kept, so later turns
	// without the search can be told that reply stands. Only a turn and a
	// reset touch it, both under busy.
	searched bool
}

// keepView stores the view of the reply at index i of the conversation. An
// empty view deletes the entry, so an old view never survives under an index
// a later reply took.
func (sess *session) keepView(i int, v view) {
	sess.mu.Lock()
	defer sess.mu.Unlock()
	if v.empty() {
		delete(sess.views, i)
		return
	}
	if sess.views == nil {
		sess.views = map[int]view{}
	}
	sess.views[i] = v
}

// dropViews forgets the views from index n of the conversation on, as
// conv.Truncate(n) forgets the messages.
func (sess *session) dropViews(n int) {
	sess.mu.Lock()
	defer sess.mu.Unlock()
	maps.DeleteFunc(sess.views, func(i int, _ view) bool { return i >= n })
}

func (sess *session) viewAt(i int) view {
	sess.mu.Lock()
	defer sess.mu.Unlock()
	return sess.views[i]
}

type server struct {
	client *plexon.Client
	web    bool

	mu       sync.Mutex
	sessions map[string]*session
}

func newServer(client *plexon.Client, web bool) http.Handler {
	s := &server{client: client, web: web, sessions: map[string]*session{}}
	static, err := fs.Sub(staticFiles, "static")
	if err != nil {
		panic(err)
	}
	mux := http.NewServeMux()
	mux.Handle("GET /", http.FileServerFS(static))
	mux.HandleFunc("GET /api/config", s.config)
	mux.HandleFunc("GET /api/history", s.history)
	mux.HandleFunc("POST /api/chat", s.chat)
	mux.HandleFunc("POST /api/reset", s.reset)
	mux.HandleFunc("GET /api/balance", s.balance)
	return mux
}

// session answers the visitor's session, making one on the first visit.
//
// A real company would not mint an id here. It would read its own login and
// use its own customer id as the handle, so that the same person is the same
// Plexon account on every device.
func (s *server) session(w http.ResponseWriter, r *http.Request) *session {
	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, sess := range s.sessions {
		if now.Sub(time.Unix(sess.lastSeen.Load(), 0)) > sessionIdle && !sess.busy.Load() {
			delete(s.sessions, id)
		}
	}
	if c, err := r.Cookie(cookieName); err == nil {
		if sess, ok := s.sessions[c.Value]; ok {
			sess.lastSeen.Store(now.Unix())
			return sess
		}
	}
	// Two separate random values: the cookie is a secret, the handle is
	// not (it is sent to Plexon and written to the log).
	raw := make([]byte, 26)
	if _, err := rand.Read(raw); err != nil {
		panic(err)
	}
	id := hex.EncodeToString(raw[:16])
	sess := &session{handle: "web-" + hex.EncodeToString(raw[16:])}
	sess.lastSeen.Store(now.Unix())
	s.sessions[id] = sess
	http.SetCookie(w, &http.Cookie{
		Name: cookieName, Value: id, Path: "/",
		// Behind a proxy that ends TLS, r.TLS is nil: set Secure to true
		// there.
		HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: r.TLS != nil,
		MaxAge: int(sessionIdle.Seconds()),
	})
	return sess
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

type line struct {
	Role   string   `json:"role"`
	Text   string   `json:"text"`
	Images []string `json:"images,omitempty"`
	view
}

// view is what the page needs to show a reply that used the web again, beside
// its plain text: where its citation marks sit, the sources they number, the
// other results the web turn found, and whether the web was not available.
type view struct {
	Marks []mark `json:"marks,omitempty"`
	// Sources are the cited sources, in the order of their numbers.
	Sources []source `json:"sources,omitempty"`
	// Results are the pages the turn found and the reply did not cite, in
	// the order found, with no number.
	Results []source `json:"results,omitempty"`
	NoWeb   bool     `json:"no_web,omitempty"`
}

func (v view) empty() bool {
	return len(v.Marks) == 0 && len(v.Sources) == 0 && len(v.Results) == 0 && !v.NoWeb
}

// mark is one citation mark. At is where it sits in the reply's text,
// counted the way the page's strings count (UTF-16 code units).
type mark struct {
	At int `json:"at"`
	N  int `json:"n"`
}

// source is a page a reply found or read. N is the number its marks use, set
// only on a source the reply cited.
type source struct {
	N     int    `json:"n,omitempty"`
	Title string `json:"title,omitempty"`
	URL   string `json:"url"`
	Site  string `json:"site,omitempty"`
}

// config tells the page which controls this server offers. Today that is one:
// the web switches, shown only when the server was started with -web.
func (s *server) config(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]bool{"web": s.web})
}

// history answers the transcript, for a page that was reloaded.
func (s *server) history(w http.ResponseWriter, r *http.Request) {
	sess := s.session(w, r)
	lines := []line{}
	for i, m := range sess.conv.Messages() {
		// The history also holds tool calls and their results. They are
		// for the model, not the page.
		l := line{Role: m.Role}
		for _, p := range m.Content.Parts {
			if p.ImageURL != nil {
				l.Images = append(l.Images, p.ImageURL.URL)
			}
		}
		if len(m.Content.Parts) > 0 {
			l.Text = m.Content.String()
		} else {
			l.Text = m.Content.Text
		}
		if m.Role == plexon.RoleTool || (l.Text == "" && len(l.Images) == 0) {
			continue
		}
		if m.Role == plexon.RoleAssistant {
			// The marks were placed in the text the page was shown.
			l.Text = shownText(l.Text)
			l.view = sess.viewAt(i)
		}
		lines = append(lines, l)
	}
	writeJSON(w, http.StatusOK, map[string]any{"messages": lines})
}

func (s *server) reset(w http.ResponseWriter, r *http.Request) {
	sess := s.session(w, r)
	// Take the same flag a turn takes, so a reset cannot land between a
	// turn's mark and its rollback.
	if !sess.busy.CompareAndSwap(false, true) {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "Wait for the answer to finish first."})
		return
	}
	defer sess.busy.Store(false)
	sess.conv.Reset()
	sess.dropViews(0)
	sess.searched = false
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// balance shows one call that is not chat. It is here for the developer who
// reads this example: a real shop would not show its pool to a customer.
func (s *server) balance(w http.ResponseWriter, r *http.Request) {
	sess := s.session(w, r)
	bal, err := s.client.Account(sess.handle).Balance(r.Context())
	if errors.Is(err, plexon.ErrAccountNotFound) {
		// Reading never creates an account. The first message will.
		writeJSON(w, http.StatusOK, map[string]any{"new": true})
		return
	}
	if err != nil {
		log.Printf("balance for %s: %v", sess.handle, err)
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "The balance could not be read."})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"available_credits": bal.Available.Credits})
}

// event is what this server sends its own page. It is this example's wire
// format, not Plexon's: the page needs these eight kinds and learns nothing
// else. A step is a sentence this server words about one step on the web;
// results are pages the web turn found that the page had not been sent yet,
// with no number; a cite is a mark, by number, for the end of the text
// written so far, and carries its source, numbered, on its first citation.
type event struct {
	Type    string   `json:"type"` // picture, delta, tool, step, results, cite, done, error
	Text    string   `json:"text,omitempty"`
	N       int      `json:"n,omitempty"`
	Source  *source  `json:"source,omitempty"`
	Sources []source `json:"sources,omitempty"`
	// NoWeb is set on done when the turn asked for the web and the model
	// that answered runs no web tools.
	NoWeb  bool    `json:"no_web,omitempty"`
	Tokens int     `json:"tokens,omitempty"`
	Cost   float64 `json:"cost_credits,omitempty"`
}

// chat takes the customer's message, asks Plexon for the reply with the whole
// conversation, and passes the reply on as it is written. When the model asks
// for a tool Plexon runs, it runs the tool and asks again.
func (s *server) chat(w http.ResponseWriter, r *http.Request) {
	sess := s.session(w, r)
	var in struct {
		Message string `json:"message"`
		// Images are pictures the customer attached, as data URIs.
		Images []string `json:"images"`
		// Web is the visitor's choice of web switches for this message.
		// Without -web it is not read at all.
		Web struct {
			Search   bool `json:"search"`
			ReadURLs bool `json:"read_urls"`
			Deep     bool `json:"deep"`
		} `json:"web"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBodyBytes)).Decode(&in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "The message could not be read. A picture may be too large."})
		return
	}
	text := strings.TrimSpace(in.Message)
	switch {
	case text == "" && len(in.Images) == 0:
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Write a message first."})
		return
	case utf8.RuneCountInString(text) > maxMessageLen:
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "That message is too long. Keep it under 2,000 characters."})
		return
	case len(in.Images) > maxImages:
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Send at most three pictures in one message."})
		return
	}
	for _, img := range in.Images {
		if !validPicture(img) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "That picture cannot be used. Send a JPEG, PNG, GIF or WebP under 5 MB."})
			return
		}
	}
	// The web switches count only on a server started with -web. Plexon
	// refuses Deep without Search too, but only after the turn started:
	// refusing here costs nothing and the customer reads why.
	var web *plexon.WebTools
	if s.web && (in.Web.Search || in.Web.ReadURLs || in.Web.Deep) {
		if in.Web.Deep && !in.Web.Search {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Deep search needs Search the web. Turn both on, or neither."})
			return
		}
		web = &plexon.WebTools{Search: in.Web.Search, ReadURLs: in.Web.ReadURLs, Deep: in.Web.Deep}
	}
	// One turn at a time per customer: two at once would both read the
	// same history and one reply would be lost.
	if !sess.busy.CompareAndSwap(false, true) {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "Wait for the answer to finish first."})
		return
	}
	defer sess.busy.Store(false)

	// A picture link in the words is downloaded here and sent as a picture.
	images := in.Images
	var fetched []string
	if room := maxImages - len(images); room > 0 {
		for _, link := range pictureLink.FindAllString(text, room) {
			data, err := fetchPicture(r.Context(), link)
			if err != nil {
				log.Printf("chat for %s: picture link: %v", sess.handle, err)
				writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": "That picture link could not be opened. Attach the picture with the picture button instead."})
				return
			}
			images = append(images, data)
			fetched = append(fetched, data)
		}
	}
	message := userMessage(text, images)

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	flusher, _ := w.(http.Flusher)
	send := func(ev event) {
		b, _ := json.Marshal(ev)
		_, _ = w.Write([]byte("data: " + string(b) + "\n\n"))
		if flusher != nil {
			flusher.Flush()
		}
	}

	// The page shows the pictures it attached. One this server downloaded
	// from a link is new to it.
	for _, data := range fetched {
		send(event{Type: "picture", Text: data})
	}

	// The server keeps no history, so every call sends all of it. A turn
	// that fails must leave none behind: remember where it started.
	mark := sess.conv.Len()
	sess.conv.Add(message)

	// The request's context ends when the customer closes the page or
	// presses stop, and that ends the call to Plexon with it.
	ctx := r.Context()
	acct := s.client.Account(sess.handle)

	// A turn uses the web or Plexon's tools, never both: Plexon refuses web
	// tools sent with tools of your own, before anything is spent. So a web
	// turn sends no tools and the food lookup is not there for it, and its
	// role says what it can do in place of naming the lookup.
	//
	// The switches start off on the page and stay as the visitor set them.
	// Every search adds its results to the turn's input tokens, so the web
	// is the visitor's choice per message, not this server's default. And
	// Plexon caches a call with web tools apart from one without: a
	// conversation that keeps one choice keeps its cached prompt, and one
	// that switches back and forth pays for the whole prompt at each switch.
	var tools []plexon.Tool
	if web == nil {
		tools = s.hostedTools(ctx, acct)
	}
	// The role follows what each call holds: the last round of the tool loop
	// offers no tools, keeps the turn's role and is told no tools are left.
	shape := scope{web: web, tools: len(tools) > 0, webOffered: s.web, searchedBefore: sess.searched}

	var (
		shown  strings.Builder // every piece of text the customer has seen
		tokens int
		micro  int64 // the turn's cost in microcredits, over all its calls
		cites  citer // the reply's sources and its citation marks
	)
	fail := func(err error) {
		if errors.Is(err, context.Canceled) && shown.Len() > 0 {
			// The customer stopped a reply part of the way. Keep their
			// message and what they saw, and drop the tool traffic of
			// the turn: a tool call with no result after it would make
			// the history invalid. No view sits at or after mark: views
			// are kept only for replies, and keepView overwrites the slot.
			sess.conv.Truncate(mark + 1)
			sess.conv.Add(plexon.AssistantText(shown.String()))
			sess.keepView(mark+1, cites.view(false))
			sess.searched = sess.searched || web != nil
			return
		}
		sess.conv.Truncate(mark)
		log.Printf("chat for %s: %v", sess.handle, err)
		send(event{Type: "error", Text: customerMessage(err)})
	}

	// One turn may take several calls. When the model asks for a tool, this
	// server runs it and calls again with the result, until the model
	// answers in words. The last round offers no tools, so it must.
	for round := 0; ; round++ {
		msgs := sess.conv.Messages()
		if web != nil {
			msgs = textOnly(msgs)
		}
		shape.lastRound = shape.tools && round >= maxToolRounds
		req := plexon.ChatRequest{
			Messages:     msgs,
			Persona:      shopRole(shape),
			Instructions: shopFacts,
			SmallPrompt:  true,
			SessionID:    sess.handle,
			SystemInfo:   &plexon.SystemInfo{DateTime: time.Now().Format(time.DateOnly)},
			WebTools:     web,
		}
		if round < maxToolRounds {
			req.Tools = tools
		}
		stream, err := acct.ChatStream(ctx, req)
		if err != nil {
			fail(err)
			return
		}
		wrote := false
		for stream.Next() {
			switch ev := stream.Event(); ev.Type {
			case plexon.ChatContent:
				if !wrote && shown.Len() > 0 {
					// A new round continues in the same bubble.
					send(event{Type: "delta", Text: "\n\n"})
					shown.WriteString("\n\n")
				}
				wrote = true
				text := shownText(ev.Text)
				send(event{Type: "delta", Text: text})
				shown.WriteString(text)
				cites.wrote()
			case plexon.ChatWebTool:
				send(event{Type: "step", Text: stepSentence(ev.WebTool)})
			case plexon.ChatSources:
				if fresh := cites.add(ev.Sources); len(fresh) > 0 {
					send(event{Type: "results", Sources: fresh})
				}
			case plexon.ChatCitation:
				// A citation follows the text it supports, so its mark
				// goes at the end of what was written so far.
				if n, first := cites.cite(*ev.Citation, utf16Len(shown.String())); n > 0 {
					send(event{Type: "cite", N: n, Source: first})
				}
			}
		}
		stream.Close()
		reply := stream.Response()
		if err := stream.Err(); err != nil {
			fail(err)
			return
		}
		if reply.Usage != nil {
			tokens += reply.Usage.TotalTokens
		}
		if reply.Metered != nil {
			micro += reply.Metered.CostMicrocredits
		}

		if len(reply.ToolCalls) == 0 {
			if reply.Response == "" {
				// Nothing to show and nothing worth keeping: an empty
				// assistant message would confuse every later turn.
				fail(errors.New("the reply was empty"))
				return
			}
			// The model's history gets the reply as plain text. The marks
			// and sources are kept beside it, for a page that reloads.
			// A web turn has a single round, so the marks, placed in
			// everything shown, fall in this one message.
			noWeb := web != nil && reply.Web != nil && !reply.Web.Served
			sess.conv.Add(reply.Message())
			sess.keepView(sess.conv.Len()-1, cites.view(noWeb))
			sess.searched = sess.searched || (web != nil && !noWeb)
			send(event{Type: "done", NoWeb: noWeb, Tokens: tokens, Cost: float64(micro) / 1e6})
			return
		}

		if round >= maxToolRounds {
			// It was offered no tools this round and asked anyway.
			fail(errors.New("the model kept asking for tools"))
			return
		}

		// The model asked for tools. Its message goes into the history as
		// it came, and every call in it gets a result, even a failed one:
		// the model's side refuses a call left unanswered.
		sess.conv.Add(reply.Message())
		send(event{Type: "tool"})
		for _, call := range reply.ToolCalls {
			log.Printf("chat for %s: running %s", sess.handle, call.Function.Name)
			result, err := acct.RunToolCall(ctx, call)
			if err != nil {
				if ctx.Err() != nil {
					fail(ctx.Err())
					return
				}
				log.Printf("tool %s for %s: %v", call.Function.Name, sess.handle, err)
				result = plexon.ToolResult(call, "The tool is not available right now.")
			}
			sess.conv.Add(result)
		}
	}
}

// hostedTools answers the tools Plexon runs, in the shape a chat request
// takes. Today that is plexon_nutrition, a food lookup. The library keeps the
// list for an hour. A failure here is not worth losing the turn over: the
// assistant then answers without tools.
func (s *server) hostedTools(ctx context.Context, acct *plexon.Account) []plexon.Tool {
	hosted, err := acct.HostedTools(ctx)
	if err != nil {
		log.Printf("hosted tools: %v", err)
		return nil
	}
	tools := make([]plexon.Tool, 0, len(hosted))
	for _, t := range hosted {
		tools = append(tools, t.Tool())
	}
	return tools
}

// citer keeps the pages one reply found, numbers the ones it cites and places
// its citation marks. A source is numbered at its first citation, one number
// per address, so the marks in a reply read 1, 2, 3 in order and agree with
// the list under it. A page found and never cited gets no number.
//
// Every address here comes from a search result or a page the model read,
// so it is as untrusted as anything a customer writes. An address that is
// not a plain http or https one is dropped and never passed on. The page only
// links to it, opened in a new tab without a referrer; it never loads it.
type citer struct {
	found   []source       // the pages found, in the order first seen
	seen    map[string]int // an address's place in found
	numbers map[string]int // an address's number, once cited
	cited   []source       // the cited sources, in number order
	marks   []mark
	// here holds the numbers marked since the last piece of text, so two
	// citations of one page at one place make one mark.
	here map[int]bool
}

// add keeps the pages not seen before and answers them.
func (c *citer) add(src []plexon.Source) []source {
	var fresh []source
	for _, s := range src {
		if _, ok := c.seen[s.URL]; ok || !webAddress(s.URL) {
			continue
		}
		if c.seen == nil {
			c.seen = map[string]int{}
		}
		c.seen[s.URL] = len(c.found)
		r := source{Title: s.Title, URL: s.URL, Site: s.SiteName}
		c.found = append(c.found, r)
		fresh = append(fresh, r)
	}
	return fresh
}

// cite answers the number of the citation's mark, placed at the offset at, 0
// for none, and the source with its number when this is its first citation.
// A page among the results keeps the title and site the search gave it.
func (c *citer) cite(cit plexon.Citation, at int) (n int, first *source) {
	if !webAddress(cit.URL) {
		return 0, nil
	}
	n, ok := c.numbers[cit.URL]
	if !ok {
		if c.numbers == nil {
			c.numbers = map[string]int{}
		}
		n = len(c.cited) + 1
		c.numbers[cit.URL] = n
		s := source{N: n, Title: cit.Title, URL: cit.URL}
		if i, ok := c.seen[cit.URL]; ok {
			s.Site = c.found[i].Site
			if c.found[i].Title != "" {
				s.Title = c.found[i].Title
			}
		}
		c.cited = append(c.cited, s)
		first = &s
	}
	if c.here[n] {
		return 0, first
	}
	if c.here == nil {
		c.here = map[int]bool{}
	}
	c.here[n] = true
	c.marks = append(c.marks, mark{At: at, N: n})
	return n, first
}

// wrote tells the citer a piece of text followed its marks.
func (c *citer) wrote() { clear(c.here) }

// view answers what the page needs to show the reply again: its marks, the
// cited sources and the pages found that it did not cite.
func (c *citer) view(noWeb bool) view {
	var rest []source
	for _, r := range c.found {
		if _, ok := c.numbers[r.URL]; !ok {
			rest = append(rest, r)
		}
	}
	return view{Marks: c.marks, Sources: c.cited, Results: rest, NoWeb: noWeb}
}

// webURL parses a plain http or https address with a host. An address that
// carries a user name or a password is refused: the page would show it, and a
// link like https://shop.example@other.example/ hides where it goes.
func webURL(address string) (*url.URL, bool) {
	u, err := url.Parse(address)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" || u.User != nil {
		return nil, false
	}
	return u, true
}

func webAddress(address string) bool {
	_, ok := webURL(address)
	return ok
}

// clip cuts s to n characters, marking the cut.
func clip(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n]) + "..."
}

// stepSentence words one step on the web for the page. It names the host of
// a page, never its whole address: the sentence is for reading at a glance.
func stepSentence(step *plexon.WebStep) string {
	host := "a page"
	if u, ok := webURL(step.URL); ok {
		host = clip(u.Hostname(), 60)
	}
	// The model wrote the query: one line, and not too long to read.
	query := clip(strings.Join(strings.Fields(step.Query), " "), 80)
	switch step.Action {
	case plexon.WebActionSearch:
		return `Searching the web for "` + query + `"`
	case plexon.WebActionOpenPage:
		return "Opening " + host
	case plexon.WebActionFindInPage:
		return "Looking in " + host + ` for "` + query + `"`
	case plexon.WebActionReadLink:
		return "Reading " + host
	default:
		return "Looking on the web"
	}
}

// utf16Len counts s the way the page's strings count it, so a mark kept for
// the history lands where the page put it.
func utf16Len(s string) int {
	n := 0
	for _, r := range s {
		n += utf16.RuneLen(r)
	}
	return n
}

// markChars are the two characters the page builds its citation marks from.
var markChars = strings.NewReplacer("\uE000", "", "\uE001", "")

// shownText answers a reply's text as the page shows it, without the two
// characters of the page's marks. It is the one place they are removed: the
// text passed on, the text a mark's place is counted in and the text the
// history gives back are all this text, so a mark lands where it was put.
func shownText(s string) string { return markChars.Replace(s) }

// textOnly answers the history as words alone, for a web turn: no tool
// results, an answer that called tools keeps its words only, and every kept
// answer goes without its reasoning. The session still keeps the whole
// history, since a later turn with tools needs it.
//
// Measured: a web turn whose history held tool calls and their results
// searched in only 4 of 7 tries and twice answered with the text of a tool
// call; the same history as words alone searched in 5 of 5.
func textOnly(msgs []plexon.Message) []plexon.Message {
	out := make([]plexon.Message, 0, len(msgs))
	for _, m := range msgs {
		switch {
		case m.Role == plexon.RoleTool:
		case m.Role == plexon.RoleAssistant && len(m.ToolCalls) > 0:
			if text := m.Content.String(); text != "" {
				out = append(out, plexon.AssistantText(text))
			}
		case m.Role == plexon.RoleAssistant:
			m.Reasoning, m.ReasoningItems = "", nil
			out = append(out, m)
		default:
			out = append(out, m)
		}
	}
	return out
}

// pictureLink finds links to pictures in a message's words.
var pictureLink = regexp.MustCompile(`(?i)https://[^\s<>"']+\.(?:jpe?g|png|gif|webp)(?:\?[^\s<>"']*)?`)

// userMessage builds the customer's message. Words alone go as text. With
// pictures the message is a list of parts: the words, then each picture as a
// data URI. A model cannot open a link it reads as text, but it does see a
// picture part.
func userMessage(text string, images []string) plexon.Message {
	if len(images) == 0 {
		return plexon.UserText(text)
	}
	var parts []plexon.ContentPart
	if text != "" {
		parts = append(parts, plexon.TextPart(text))
	}
	for _, img := range images {
		parts = append(parts, plexon.ImagePart(img))
	}
	return plexon.UserParts(parts...)
}

// fetchPicture downloads a linked picture and answers it as a data URI. It is
// a variable so the tests can stand in for the internet.
//
// The chat route also takes a picture as a plain https link, and the model's
// side then fetches it. Many sites refuse that fetch, and the turn fails with
// provider_rejected. Downloading here and sending the bytes always works, and
// the customer's own server is the one that knows which links it may follow.
var fetchPicture = fetchPublicPicture

// pictureClient downloads linked pictures. A customer chooses the link, so
// the download must never reach this server's own network: the dialer checks
// the address it is about to connect to, after the name is resolved, and a
// redirect goes through the same check.
var pictureClient = &http.Client{
	Timeout: 15 * time.Second,
	Transport: &http.Transport{
		DialContext:           (&net.Dialer{Timeout: 5 * time.Second, Control: publicOnly}).DialContext,
		TLSHandshakeTimeout:   5 * time.Second,
		ResponseHeaderTimeout: 10 * time.Second,
	},
	CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) >= 3 || req.URL.Scheme != "https" {
			return http.ErrUseLastResponse
		}
		return nil
	},
}

// publicOnly refuses a connection to anything but a public address.
func publicOnly(_, address string, _ syscall.RawConn) error {
	ap, err := netip.ParseAddrPort(address)
	if err != nil {
		return fmt.Errorf("not an address: %s", address)
	}
	ip := ap.Addr().Unmap()
	shared := netip.MustParsePrefix("100.64.0.0/10") // carrier-grade NAT
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsMulticast() || ip.IsUnspecified() || shared.Contains(ip) {
		return fmt.Errorf("%s is not a public address", ip)
	}
	return nil
}

func fetchPublicPicture(ctx context.Context, link string) (string, error) {
	u, err := url.Parse(link)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return "", errors.New("not an https link")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Accept", "image/*")
	req.Header.Set("User-Agent", "Mozilla/5.0 (compatible; company-chat-example)")
	resp, err := pictureClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("the link answered %s", resp.Status)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxImageBytes+1))
	if err != nil {
		return "", err
	}
	if len(body) > maxImageBytes {
		return "", errors.New("the picture is over 5 MB")
	}
	// The type is read from the bytes, not from what the site claims.
	kind := http.DetectContentType(body)
	switch kind {
	case "image/jpeg", "image/png", "image/gif", "image/webp":
	default:
		return "", fmt.Errorf("the link holds %s, not a picture", kind)
	}
	return plexon.DataURI(kind, body), nil
}

// validPicture reports a data URI of a picture the chat route takes, within
// the size limit. Anything else from the page is refused: this server passes
// the value on to Plexon as it is.
func validPicture(dataURI string) bool {
	rest, ok := strings.CutPrefix(dataURI, "data:image/")
	if !ok {
		return false
	}
	kind, b64, ok := strings.Cut(rest, ";base64,")
	if !ok || b64 == "" {
		return false
	}
	switch kind {
	case "jpeg", "png", "gif", "webp":
	default:
		return false
	}
	if base64.StdEncoding.DecodedLen(len(b64)) > maxImageBytes+2 {
		return false
	}
	_, err := base64.StdEncoding.DecodeString(b64)
	return err == nil
}

// customerMessage picks the sentence a customer reads. Plexon's own message
// is written for a developer and names credits and keys, so it goes to the
// log and never to the page.
func customerMessage(err error) string {
	var pe *plexon.Error
	if !errors.As(err, &pe) {
		return "The connection was lost. Try again."
	}
	switch {
	case pe.Key == plexon.KeyContextWindowExceeded:
		return "This conversation has grown too long. Start a new one."
	case pe.Key == plexon.KeyCreditsInUse, pe.Retryable():
		return "The assistant is busy. Try again in a moment."
	default:
		// Out of credits, a revoked key, a disabled account: the shop's
		// problem to fix, not the customer's.
		return "The assistant is not available right now. Call the shop on 555 0142."
	}
}

func main() {
	// The key, the address and the server default to environment
	// variables, so a deployment can keep the key out of its command line.
	// -web has no variable: the web is switched on where the server starts.
	key := flag.String("key", os.Getenv("PLEXON_COMPANY_KEY"), "your company key, plx_c_... (default $PLEXON_COMPANY_KEY)")
	addr := flag.String("addr", envOr("ADDR", "localhost:8090"), "the address this server listens on")
	base := flag.String("server", envOr("PLEXON_BASE_URL", plexon.DefaultBaseURL), "the Plexon server")
	web := flag.Bool("web", false, "let the help desk search the web and read links")
	flag.Parse()

	if !strings.HasPrefix(*key, "plx_c_") {
		fmt.Fprintln(os.Stderr, "A company key is needed: -key plx_c_... or PLEXON_COMPANY_KEY.")
		flag.Usage()
		os.Exit(2)
	}
	client := plexon.New(*key, plexon.WithBaseURL(*base), plexon.WithUserAgent("company-chat-example"))
	srv := &http.Server{Addr: *addr, Handler: newServer(client, *web), ReadHeaderTimeout: 10 * time.Second}
	log.Printf("Crumb & Kettle help desk on http://%s", *addr)
	log.Fatal(srv.ListenAndServe())
}

func envOr(name, def string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return def
}
