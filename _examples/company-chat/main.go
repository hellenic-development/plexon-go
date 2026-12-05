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
	"slices"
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
// The role is built per turn by shopRole from these pieces, because it says
// what THIS call can do: the tools it holds, or the web inside the one call.
// It carries no line that works around a missing tool: Plexon tells a call
// that holds no tools that it has none, and does not serve a reply that is
// the text of a tool call. Every round of a turn sends the same role, the
// last round of the tool loop too (see lastRoundNote).
const (
	roleCommon = `You are the help desk assistant of Crumb & Kettle, a small neighbourhood bakery.
Call yourself the Crumb & Kettle assistant. Answer in short, friendly sentences. Write Markdown where it helps the reader: a table for figures side by side, a list for steps or items.
Use only the shop facts you were given. When you do not know something about the shop, say so and suggest calling the shop.`

	// rolePicture holds on every turn: picture links are downloaded here and
	// sent as pictures, with or without the web.
	rolePicture = `A link to a picture in the customer's message reaches you as that picture, so describe what you see and do not say you cannot open it.`

	// roleFood is for a turn that holds Plexon's food lookup.
	roleFood = `For a question about calories or nutrition, look the food up with the plexon_nutrition tool, and say that the figures are for a typical item, not the shop's own recipe.
When the customer sends a picture of food, name each food you can see in it with your estimate of its weight in grams, look those up with the plexon_nutrition tool, and say that weights read from a photo are estimates.`

	// roleTools is for a turn that holds the food lookup and not the web,
	// the role this example has always sent.
	roleTools = roleFood + "\n" + rolePicture + ` Any other link you cannot open: say so, and never guess what a link shows from its address.`

	// roleWeb is for a turn that holds Plexon's web search and page reader.
	roleWeb = `When a question needs more than the shop facts, search the web with the plexon_web_search tool. When the customer sends links, read them with the plexon_read_url tool, all of them in one call.`

	// roleKnowledge is for a turn that holds the knowledge tools; %s is the
	// store's name. Its first line widens roleCommon's "use only the shop
	// facts": without it the model refuses to answer from the documents.
	// Its second line points at the passages the call's Knowledge field
	// hands over first, so a question they answer takes one call.
	roleKnowledge = `Beside the shop facts you may also use the shop's stored documents, "%s". The shop facts come first.
Passages of the documents found for the customer's message come with it. For any question the shop facts do not answer, answer from those passages when they hold the answer; when they do not, search the documents with the plexon_knowledge_search tool before you answer or say you do not know. Write query as a standalone phrase in the language the documents are written in, and put other wordings in queries.
When a result is cut short or you need the text around it, read around it with the plexon_knowledge_read tool and the result's ref.
When an answer comes from the documents, say which document.`

	// roleKnowledgeEnd ends the knowledge lines of a turn without the web.
	roleKnowledgeEnd = `When the documents do not answer the question either, say so and suggest calling the shop.`

	// roleWebAfterKnowledge takes roleWeb's place on a turn that also holds
	// the knowledge tools: the documents come before the web.
	roleWebAfterKnowledge = `When neither the shop facts nor the documents answer a question, say so, then search the web with the plexon_web_search tool. When the customer sends links, read them with the plexon_read_url tool, all of them in one call.`

	roleShopFirst = `Answer questions about the shop from the shop facts first.`
	// roleBoth is for a turn sent with Search in one call.
	roleBoth = `When a question needs more, you may search the web, and you may read the links in the customer's message.`
	roleSay  = `Say where each answer came from: the shop facts, or the page you found it on.`

	// roleEarlierWeb ends the role of every turn that can reach the web in a
	// conversation that had a one-call search. The history is plain text, so
	// the model cannot see that an earlier reply came from a search. Asked
	// "are you sure?" without this line, it searched again and confirmed in
	// 5 of 5 conversations, and in 4 of them also said its first answer came
	// from memory or went out unchecked.
	roleEarlierWeb = `Earlier replies in this conversation may have come from a web search that this history does not show. They stand: do not say they came from memory or went unchecked. When the customer asks you to check one, search again.`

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
	// hasWebTools is a turn whose tools include Plexon's web search and
	// page reader.
	hasWebTools bool
	// hasKnowledge is a turn whose tools include the knowledge tools, which
	// read the store named storeName.
	hasKnowledge bool
	storeName    string
	// searchedBefore is a conversation that kept a reply of a one-call turn
	// the web served.
	searchedBefore bool
}

// shopRole answers the role of one call.
//
// A turn with tools on a server without -web gets the role this example has
// always sent, word for word, on every round. With -knowledge the knowledge
// lines come after the food lookup's and before the web's.
//
// The role is the same on every round of a turn, the last one included: it
// opens every call, so one changed byte here would cost the cached prompt of
// the whole call.
func shopRole(c scope) string {
	var lines []string
	knowledge := fmt.Sprintf(roleKnowledge, strings.Join(strings.Fields(c.storeName), " "))
	switch {
	case c.web != nil:
		lines = []string{roleCommon, roleShopFirst, roleBoth, roleSay, rolePicture}
	case c.hasWebTools && c.hasKnowledge:
		lines = []string{roleCommon, roleShopFirst, roleFood, rolePicture, knowledge, roleWebAfterKnowledge, roleSay}
	case c.hasWebTools:
		lines = []string{roleCommon, roleShopFirst, roleFood, rolePicture, roleWeb, roleSay}
	case c.hasKnowledge:
		lines = []string{roleCommon, roleTools, knowledge, roleKnowledgeEnd}
	case c.tools:
		lines = []string{roleCommon, roleTools}
	default:
		lines = []string{roleCommon, rolePicture}
	}
	if c.searchedBefore && (c.web != nil || c.hasWebTools) {
		lines = append(lines, roleEarlierWeb)
	}
	return strings.Join(lines, "\n")
}

// The two tools Plexon runs that reach the web. They are named here, once:
// a server started without -web leaves them out of every call, and the tool
// loop words their steps and lists the pages they found.
const (
	toolWebSearch = "plexon_web_search"
	toolReadURL   = "plexon_read_url"
	// toolNutrition is the food lookup, which every turn with tools holds.
	toolNutrition = "plexon_nutrition"
)

var webToolNames = map[string]bool{toolWebSearch: true, toolReadURL: true}

// knowledgeToolNames are the two tools that read the company's knowledge
// stores. A server started with -knowledge offers them, and runs every call
// of them itself, fenced to the one store (runKnowledge).
var knowledgeToolNames = map[string]bool{plexon.KnowledgeSearchTool: true, plexon.KnowledgeReadTool: true}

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
	// with tool results. Each round is a charged call to the model, and a
	// search or a page read is charged too. A searched answer is typically a
	// search, a read of one to three of its pages, then the answer. The
	// round after the last of them keeps the tools in the request and sends
	// tool_choice none, so the model answers in words.
	maxToolRounds = 3
)

// lastRoundNote is added as the final line of the last tool result before
// the last round, the one that sends tool_choice none.
//
// It rides a tool result, not a message of its own, and the last round keeps
// the turn's role and tools. That keeps part of the opening in the prompt
// cache, not all of it: the model's host leaves the tools out of a call under
// tool_choice none, so less is read from cache than in the round before, but
// far more than with a changed role and no tools (the README has the
// measurement). none stays because it is the one setting under which the last
// call cannot be another tool call the server would have to refuse. A user
// message added after a tool cycle is a new question to
// Plexon: it would charge the knowledge fee again and move the passages off
// the customer's question, so the opening breaks from the question on. The
// last tool result is new text in that request anyway.
const lastRoundNote = `No more lookups on this turn: answer from what you already have.`

// withLastRoundNote answers m with lastRoundNote as the final line of its
// content.
func withLastRoundNote(m plexon.Message) plexon.Message {
	switch {
	case len(m.Content.Parts) > 0:
		m.Content.Parts = append(slices.Clone(m.Content.Parts), plexon.TextPart("\n"+lastRoundNote))
	case m.Content.Text == "":
		m.Content.Text = lastRoundNote
	default:
		m.Content.Text += "\n" + lastRoundNote
	}
	return m
}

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

	// searched is set once the reply of a one-call turn the web served is
	// kept, so later turns that can reach the web are told that reply
	// stands. Only a turn and a reset touch it, both under busy.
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
	// store is the one knowledge store -knowledge names, nil without it.
	store *knowledgeStore

	mu       sync.Mutex
	sessions map[string]*session
}

// knowledgeStore is the one knowledge store of the company this help desk
// reads. -knowledge names it, and the program finds it once, at startup.
type knowledgeStore struct {
	ID, Slug, Name string
}

// pickStore answers the store that value names: its id (in any case), its
// slug or one of its aliases. A value that names none answers the sentence
// the program ends with.
func pickStore(stores []plexon.KnowledgeStore, value string) (*knowledgeStore, error) {
	for _, st := range stores {
		if strings.EqualFold(st.ID, value) || st.Slug == value || slices.Contains(st.Aliases, value) {
			return &knowledgeStore{ID: st.ID, Slug: st.Slug, Name: st.Name}, nil
		}
	}
	has := "none"
	switch len(stores) {
	case 0:
	case 1:
		has = "1 knowledge store"
	default:
		has = fmt.Sprintf("%d knowledge stores", len(stores))
	}
	return nil, fmt.Errorf("The company has no knowledge store whose id, slug or alias is %q. It has %s.", value, has)
}

// newServer answers the shop's handler. web is the -web flag, and store the
// store -knowledge named, nil when it was not set.
func newServer(client *plexon.Client, web bool, store *knowledgeStore) http.Handler {
	s := &server{client: client, web: web, store: store, sessions: map[string]*session{}}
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
	// Store names the knowledge store the Passages came from.
	Store string `json:"store,omitempty"`
	// Passages are the passages of the company's documents the turn's
	// knowledge tools found or read, each listed once.
	Passages []passage `json:"passages,omitempty"`
}

// passage is a passage of the company's documents, as the page lists it under
// a reply. Its text is clipped: the page shows a taste of it, and the model
// read the whole of it.
type passage struct {
	// Ref is for this server alone, to list a passage once.
	Ref      string   `json:"-"`
	Document string   `json:"document"`
	Path     []string `json:"path,omitempty"`
	Key      string   `json:"key,omitempty"`
	Text     string   `json:"text"`
}

func (v view) empty() bool {
	return len(v.Marks) == 0 && len(v.Sources) == 0 && len(v.Results) == 0 && !v.NoWeb && len(v.Passages) == 0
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

// config tells the page what this server offers: the web switches, shown
// only when the server was started with -web, and the name of the knowledge
// store it reads, sent only when it was started with -knowledge.
func (s *server) config(w http.ResponseWriter, r *http.Request) {
	out := map[string]any{"web": s.web}
	if s.store != nil {
		out["knowledge"] = s.store.Name
	}
	writeJSON(w, http.StatusOK, out)
}

// history answers the transcript, for a page that was reloaded, as the live
// page showed it.
//
// A turn with tools holds one assistant message per round, and the live page
// shows them in one bubble: a new round continues after a blank line. So the
// words of a turn's rounds are joined into one reply line the same way, and
// the turn's view (the pages its tools found) goes with it. A one-call turn
// and a stopped one hold a single reply, so their text, which the marks are
// counted in, is the text that was shown.
func (s *server) history(w http.ResponseWriter, r *http.Request) {
	sess := s.session(w, r)
	lines := []line{}
	reply := -1 // the line of this turn's reply, -1 until its first round
	for i, m := range sess.conv.Messages() {
		// The history also holds tool results. They are for the model, not
		// the page.
		if m.Role == plexon.RoleTool {
			continue
		}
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
		if m.Role != plexon.RoleAssistant {
			reply = -1
			if l.Text != "" || len(l.Images) > 0 {
				lines = append(lines, l)
			}
			continue
		}
		if reply < 0 {
			lines = append(lines, line{Role: m.Role})
			reply = len(lines) - 1
		}
		turn := &lines[reply]
		// The marks were placed in the text the page was shown.
		if text := shownText(l.Text); text != "" {
			if turn.Text != "" {
				turn.Text += "\n\n"
			}
			turn.Text += text
		}
		if v := sess.viewAt(i); !v.empty() {
			turn.view = v
		}
	}
	// A line with no words and no pictures shows nothing.
	lines = slices.DeleteFunc(lines, func(l line) bool { return l.Text == "" && len(l.Images) == 0 })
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
// format, not Plexon's: the page needs these nine kinds and learns nothing
// else. A tool is the food lookup running; a step is a sentence this server
// words about one step on the web or in the company's documents; results are
// pages the turn found that the page had not been sent yet, with no number;
// passages are passages of the company's documents the turn found that the
// page had not been sent yet; a cite is a mark, by number, for the end of the
// text written so far, and carries its source, numbered, on its first
// citation.
type event struct {
	Type    string   `json:"type"` // picture, delta, tool, step, results, passages, cite, done, error
	Text    string   `json:"text,omitempty"`
	N       int      `json:"n,omitempty"`
	Source  *source  `json:"source,omitempty"`
	Sources []source `json:"sources,omitempty"`
	// NoWeb is set on done when the turn asked for the web and the model
	// that answered runs no web tools.
	NoWeb bool `json:"no_web,omitempty"`
	// Store and Passages are a passages event: the store's name and the
	// passages of it the page had not been sent yet.
	Store    string    `json:"store,omitempty"`
	Passages []passage `json:"passages,omitempty"`
	Tokens   int       `json:"tokens,omitempty"`
	Cost     float64   `json:"cost_credits,omitempty"`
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
		// Web is the visitor's choice of web switches for this message:
		// Search in one call, and Deep search with it. Without -web it is
		// not read at all.
		Web struct {
			OneCall bool `json:"one_call"`
			Deep    bool `json:"deep"`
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
	if s.web && (in.Web.OneCall || in.Web.Deep) {
		if !in.Web.OneCall {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Deep search needs Search in one call. Turn both on, or neither."})
			return
		}
		web = &plexon.WebTools{Search: true, ReadURLs: true, Deep: in.Web.Deep}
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

	// A turn holds Plexon's tools, or the web inside one call, never both:
	// Plexon refuses web tools sent with tools, before anything is spent.
	//
	// An ordinary message holds the tools this help desk offers (offers),
	// and the model picks by the question: the food lookup, with -web the
	// web search and the page reader, and with -knowledge the search and read
	// of the company's documents. Search in one call is the cheaper way for a
	// message that needs no tool of the shop's own: one call that searches
	// and reads links inside itself, so the food lookup is not there for it.
	//
	// That switch starts off on the page and stays as the visitor set it.
	// Plexon caches a call with web tools apart from one without: a
	// conversation that keeps one choice keeps its cached prompt, and one
	// that switches back and forth pays for the whole prompt at each switch.
	var tools []plexon.Tool
	if web == nil {
		tools = s.hostedTools(ctx, acct)
	}
	// The role follows what the turn holds, and every round of the turn sends
	// the same role and the same tools, the last round of the tool loop too.
	shape := scope{
		web:            web,
		tools:          len(tools) > 0,
		hasWebTools:    slices.ContainsFunc(tools, func(t plexon.Tool) bool { return webToolNames[t.Name] }),
		hasKnowledge:   slices.ContainsFunc(tools, func(t plexon.Tool) bool { return knowledgeToolNames[t.Name] }),
		searchedBefore: sess.searched,
	}
	if s.store != nil {
		shape.storeName = s.store.Name
	}
	offered := func(name string) bool {
		return slices.ContainsFunc(tools, func(t plexon.Tool) bool { return t.Name == name })
	}
	// A turn that holds the knowledge tools also asks for passages in the
	// call (Knowledge), on every call of the turn: Plexon searches the store
	// for the question and hands the passages to the model with it. Measured
	// on 50 questions, the field beside the two tools answered as many right
	// as the tools alone (48) in two thirds of the time (mean 5.4 s against
	// 7.9 s): the model answers at once when the passages hold the answer,
	// and searches in its own words when they do not. Alone, without the
	// tools, it answered 34, missing questions worded far from the documents.
	//
	// It costs 0.1 credit once per question, inside the question call's
	// metered frame; a tool round searches again for free. A one-call web
	// turn holds no tools, so it never asks: Plexon refuses the field beside
	// web tools. A picture sent with no words has nothing to search for, so
	// its turn does not ask either.
	var ask *plexon.KnowledgeAsk
	if shape.hasKnowledge && text != "" {
		ask = &plexon.KnowledgeAsk{Stores: []string{s.store.ID}}
	}

	var (
		shown  strings.Builder // every piece of text the customer has seen
		tokens int
		micro  int64 // the turn's cost in microcredits, over all its calls
		cites  citer // the reply's sources and its citation marks
		docs   shelf // the passages of the company's documents the turn found
	)
	// turnView is what the page needs to show the turn's reply again.
	turnView := func(noWeb bool) view {
		v := cites.view(noWeb)
		if len(docs.list) > 0 {
			v.Store, v.Passages = s.store.Name, docs.list
		}
		return v
	}
	fail := func(err error) {
		if errors.Is(err, context.Canceled) && shown.Len() > 0 {
			// The customer stopped a reply part of the way. Keep their
			// message and what they saw, and drop the tool traffic of
			// the turn: a tool call with no result after it would make
			// the history invalid. No view sits at or after mark: views
			// are kept only for replies, and keepView overwrites the slot.
			sess.conv.Truncate(mark + 1)
			sess.conv.Add(plexon.AssistantText(shown.String()))
			sess.keepView(mark+1, turnView(false))
			sess.searched = sess.searched || web != nil
			return
		}
		sess.conv.Truncate(mark)
		log.Printf("chat for %s: %v", sess.handle, err)
		send(event{Type: "error", Text: customerMessage(err)})
	}

	// One turn may take several calls. When the model asks for a tool, this
	// server runs it and calls again with the result, until the model
	// answers in words. The last round sends the same role and tools as the
	// others, with tool_choice none, and the last tool result before it ends
	// in lastRoundNote: the model is told to answer and may not call a tool.
	role := shopRole(shape)
	for round := 0; ; round++ {
		msgs := sess.conv.Messages()
		if web != nil {
			msgs = textOnly(msgs)
		}
		lastRound := len(tools) > 0 && round >= maxToolRounds
		req := plexon.ChatRequest{
			Messages:     msgs,
			Persona:      role,
			Instructions: shopFacts,
			SmallPrompt:  true,
			SessionID:    sess.handle,
			SystemInfo:   &plexon.SystemInfo{DateTime: time.Now().Format(time.DateOnly)},
			Tools:        tools,
			WebTools:     web,
			Knowledge:    ask,
		}
		if lastRound {
			req.ToolChoice = plexon.ToolChoiceNone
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
			case plexon.ChatKnowledge:
				// Every call of the turn searches for the same question, so
				// only the question call's search is worth a line.
				if round == 0 && ev.Knowledge != nil {
					if !ev.Knowledge.Served && ev.Knowledge.Reason != plexon.KnowledgeReasonNoQuery {
						log.Printf("chat for %s: the store could not be searched (%s)", sess.handle, ev.Knowledge.Reason)
					}
					if line := inCallStep(ev.Knowledge, s.store.Name); line != "" {
						send(event{Type: "step", Text: line})
					}
				}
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
		// The question call's metered frame holds the knowledge field's fee
		// beside the model's cost, so the turn's cost counts it once.
		if reply.Metered != nil {
			micro += reply.Metered.CostMicrocredits
		}

		if len(reply.ToolCalls) == 0 {
			if reply.Response == "" {
				// Nothing to show and nothing worth keeping: an empty
				// assistant message would confuse every later turn.
				fail(noAnswerError("the reply was empty"))
				return
			}
			// The model's history gets the reply as plain text. The marks
			// and sources are kept beside it, for a page that reloads.
			// A one-call turn has a single round, so the marks, placed in
			// everything shown, fall in this one message. A turn that used
			// the web tools has no marks, only the pages they found: the
			// model names its sources with their addresses in its words.
			noWeb := web != nil && reply.Web != nil && !reply.Web.Served
			sess.conv.Add(reply.Message())
			sess.keepView(sess.conv.Len()-1, turnView(noWeb))
			sess.searched = sess.searched || (web != nil && !noWeb)
			send(event{Type: "done", NoWeb: noWeb, Tokens: tokens, Cost: float64(micro) / 1e6})
			return
		}

		if round >= maxToolRounds {
			// It was told to answer and called a tool anyway (tool_choice
			// none is a request the model may ignore). None of the calls
			// runs. Words beside them are the answer, kept as a plain
			// message: one carrying calls with no results after them would
			// be refused on the next turn. With no words the turn fails and
			// leaves no trace, though it paid for its rounds.
			if reply.Response == "" {
				fail(noAnswerError("the model kept asking for tools"))
				return
			}
			log.Printf("chat for %s: the last round called a tool; kept its words and ran none", sess.handle)
			sess.conv.Add(plexon.AssistantText(reply.Response))
			sess.keepView(sess.conv.Len()-1, turnView(false))
			send(event{Type: "done", Tokens: tokens, Cost: float64(micro) / 1e6})
			return
		}

		// The model asked for tools. Its message goes into the history as
		// it came, and every call in it gets a result, even a failed one:
		// the model's side refuses a call left unanswered.
		//
		// A tool refused because too much is running at once (429
		// credits_in_use or rate_limited) is such a failure: the model is
		// told the tool is not available and answers in words. With no
		// credits left the tool is refused too, and so is the next call to
		// the model, by the same check: the turn then fails, leaves no trace,
		// and the customer reads the shop's sentence.
		sess.conv.Add(reply.Message())
		for _, call := range reply.ToolCalls {
			name := call.Function.Name
			// Only a tool this turn offered is run. Plexon runs the web
			// tools for any call that names them, and charges for them.
			if !offered(name) {
				log.Printf("chat for %s: the model asked for %s, which this turn did not offer", sess.handle, name)
				sess.conv.Add(plexon.ToolResult(call, msgToolUnavailable))
				continue
			}
			if knowledgeToolNames[name] {
				// The store is the flag's, whatever the model asked for.
				send(event{Type: "step", Text: knowledgeStep(call, s.store.Name)})
				log.Printf("chat for %s: running %s", sess.handle, name)
				ans, err := s.runKnowledge(ctx, acct, call)
				if err != nil {
					if ctx.Err() != nil {
						fail(ctx.Err())
						return
					}
					log.Printf("tool %s for %s: %v", name, sess.handle, err)
					ans.text = msgToolUnavailable
				}
				micro += ans.cost
				if fresh := docs.add(ans.passages); len(fresh) > 0 {
					send(event{Type: "passages", Store: s.store.Name, Passages: fresh})
				}
				sess.conv.Add(plexon.ToolResult(call, ans.text))
				continue
			}
			if webToolNames[name] {
				send(event{Type: "step", Text: toolStep(call)})
			} else {
				send(event{Type: "tool"})
			}
			if args := strings.TrimSpace(call.Function.Arguments); args != "" && !json.Valid([]byte(args)) {
				// Plexon would never see it. The model can correct it.
				sess.conv.Add(plexon.ToolResult(call, msgBadArguments))
				continue
			}
			log.Printf("chat for %s: running %s", sess.handle, name)
			result, err := acct.RunToolCall(ctx, call)
			if err != nil {
				if ctx.Err() != nil {
					fail(ctx.Err())
					return
				}
				log.Printf("tool %s for %s: %v", name, sess.handle, err)
				result = plexon.ToolResult(call, msgToolUnavailable)
			} else if webToolNames[name] {
				if fresh := cites.add(toolPages(result.Content.String())); len(fresh) > 0 {
					send(event{Type: "results", Sources: fresh})
				}
			}
			sess.conv.Add(result)
		}
		if len(tools) > 0 && round+1 == maxToolRounds {
			// The next round is the last: its words ride this round's last
			// tool result, which the history keeps as sent, so the next
			// turn opens with the same bytes.
			n := sess.conv.Len()
			final := sess.conv.Messages()[n-1]
			sess.conv.Truncate(n - 1)
			sess.conv.Add(withLastRoundNote(final))
		}
	}
}

// hostedTools answers the tools Plexon runs that this help desk offers, in
// the shape a chat request takes and in the order Plexon lists them. The
// library keeps the list for an hour. A failure here is not worth losing the
// turn over: the assistant then answers without tools.
func (s *server) hostedTools(ctx context.Context, acct *plexon.Account) []plexon.Tool {
	hosted, err := acct.HostedTools(ctx)
	if err != nil {
		log.Printf("hosted tools: %v", err)
		return nil
	}
	tools := make([]plexon.Tool, 0, len(hosted))
	for _, t := range hosted {
		if s.offers(t.Name) {
			tools = append(tools, t.Tool())
		}
	}
	return tools
}

// offers reports a tool this help desk offers. The list is fixed: the food
// lookup always, the web pair with -web, the knowledge pair with -knowledge.
// Plexon lists more tools than these, and lists new ones over time, and none
// of them is sent: a bakery's help desk has no use for a drug lookup, and
// every tool in a request is input the model reads on every call.
func (s *server) offers(name string) bool {
	switch {
	case name == toolNutrition:
		return true
	case webToolNames[name]:
		return s.web
	case knowledgeToolNames[name]:
		return s.store != nil
	}
	return false
}

// toolStep words a call to one of the web tools for the page, as stepSentence
// words a step of the one-call path. The model wrote the arguments; ones
// that do not decode still get a sentence.
func toolStep(call plexon.ToolCall) string {
	var args struct {
		Query string   `json:"query"`
		URLs  []string `json:"urls"`
	}
	ok := call.DecodeArguments(&args) == nil
	switch {
	case call.Function.Name == toolWebSearch && ok && strings.TrimSpace(args.Query) != "":
		return stepSentence(&plexon.WebStep{Action: plexon.WebActionSearch, Query: args.Query})
	case call.Function.Name == toolWebSearch:
		return "Searching the web"
	case ok && len(args.URLs) == 1:
		return stepSentence(&plexon.WebStep{Action: plexon.WebActionReadLink, URL: args.URLs[0]})
	case ok && len(args.URLs) > 1:
		return fmt.Sprintf("Reading %d pages", len(args.URLs))
	default:
		return "Reading a page"
	}
}

// toolPages answers the pages a web tool's answer holds, for the list under
// the reply: a search's results, and the pages a read returned. A page that
// could not be read is left out. Text that does not decode, such as a
// sentence that says what was wrong with the call, holds no pages.
//
// The addresses are as untrusted as the one-call path's: citer.add drops any
// that is not a plain web address.
func toolPages(text string) []plexon.Source {
	var out struct {
		Results []plexon.Source `json:"results"`
		Pages   []struct {
			URL   string `json:"url"`
			Title string `json:"title"`
			Error string `json:"error"`
		} `json:"pages"`
	}
	if json.Unmarshal([]byte(text), &out) != nil {
		return nil
	}
	pages := out.Results
	for _, p := range out.Pages {
		if p.Error == "" {
			pages = append(pages, plexon.Source{Title: p.Title, URL: p.URL})
		}
	}
	return pages
}

// The sentences a tool message may hold when a tool did not answer.
const (
	msgToolUnavailable = "The tool is not available right now."
	msgBadArguments    = "The arguments of that call were not valid JSON."
	// msgEmptyQuery is the knowledge search's own sentence for an empty
	// query. The library refuses one before it sends anything, so this
	// server gives the model the tool's words itself.
	msgEmptyQuery = "query is empty. Send what to look for, in the language the documents are written in."
	// msgNotOurStore answers a read whose answer came from another store
	// of the company (see runKnowledge).
	msgNotOurStore = "That passage is not among the documents this help desk reads."
	// msgSearchArgs and msgReadArgs answer arguments that are JSON but do
	// not fit the tool (see decodeKnowledgeArgs).
	msgSearchArgs = "The arguments did not fit the tool. plexon_knowledge_search takes query (a string), queries (a list of strings), stores (a list of strings) and max_results (a whole number)."
	msgReadArgs   = "The arguments did not fit the tool. plexon_knowledge_read takes ref, store and document (strings), and before, after, page and max_chars (whole numbers)."
)

// knowledgeAnswer is what one call of a knowledge tool gives the turn.
type knowledgeAnswer struct {
	text     string    // the tool message the model reads
	passages []passage // the passages the page lists under the reply
	cost     int64     // what the call cost, in microcredits
}

// runKnowledge runs one call of a knowledge tool for the model. The store is
// fixed by -knowledge and never by the model's arguments, so nothing a
// visitor writes can make the help desk read another store of the company:
//
//   - A search is sent with the one store's id in Stores, whatever stores
//     the model named, also none.
//   - A read without a ref is sent with the one store's id in Store, so a
//     call with no arguments lists that store's documents and never the
//     company's stores.
//   - A ref names its own passage, and a ref of another store of the same
//     company resolves on the server. So a read's answer that names another
//     store is not passed on: the model reads msgNotOurStore, and the page
//     gets nothing of it. It was served, so its fee still counts.
//
// The model reads a served answer as the typed result in JSON, without its
// fee, and a refusal as the tool's own sentence, so it can correct the call.
// Any other error is returned, for the loop to treat as it treats a failed
// tool.
func (s *server) runKnowledge(ctx context.Context, acct *plexon.Account, call plexon.ToolCall) (knowledgeAnswer, error) {
	if call.Function.Name == plexon.KnowledgeSearchTool {
		var req plexon.KnowledgeSearchRequest
		if msg := decodeKnowledgeArgs(call, &req); msg != "" {
			return knowledgeAnswer{text: msg}, nil
		}
		if strings.TrimSpace(req.Query) == "" {
			return knowledgeAnswer{text: msgEmptyQuery}, nil
		}
		req.Stores = []string{s.store.ID}
		res, err := acct.KnowledgeSearch(ctx, req)
		if err != nil {
			return refused(err)
		}
		ans := knowledgeAnswer{cost: microOf(res.Metered)}
		for _, h := range res.Results {
			ans.passages = append(ans.passages, newPassage(h.Ref, h.Document, h.Path, h.Key, h.Text))
		}
		res.Metered = nil
		ans.text = asJSON(res)
		return ans, nil
	}

	var req plexon.KnowledgeReadRequest
	if msg := decodeKnowledgeArgs(call, &req); msg != "" {
		return knowledgeAnswer{text: msg}, nil
	}
	// The server trims the ref, and a blank one is a read with no ref.
	req.Ref = strings.TrimSpace(req.Ref)
	if req.Ref == "" {
		req.Store = s.store.ID
	}
	res, err := acct.KnowledgeRead(ctx, req)
	if err != nil {
		return refused(err)
	}
	ans := knowledgeAnswer{cost: microOf(res.Metered)}
	// Every read this help desk may show names its store. The company's list
	// of stores names none, and a store renamed since startup names another
	// slug: both are dropped.
	if s.store.Slug == "" || res.Store != s.store.Slug {
		log.Printf("knowledge read: dropped an answer that names the store %q; this help desk reads %q (restart it after changing the store's slug)", res.Store, s.store.Slug)
		ans.text = msgNotOurStore
		return ans, nil
	}
	if res.Kind() == plexon.KnowledgeReadPassages {
		for _, p := range res.Passages {
			ans.passages = append(ans.passages, newPassage(p.Ref, res.Document, p.Path, p.Key, p.Text))
		}
	}
	res.Metered = nil
	ans.text = asJSON(res)
	return ans, nil
}

// refused answers a knowledge tool's refusal as its own sentence for the
// model. Any other error is returned as it is.
func refused(err error) (knowledgeAnswer, error) {
	if te, ok := errors.AsType[*plexon.ToolError](err); ok {
		if strings.TrimSpace(te.Message) == "" {
			return knowledgeAnswer{text: msgToolUnavailable}, nil
		}
		return knowledgeAnswer{text: te.Message}, nil
	}
	return knowledgeAnswer{}, err
}

// decodeKnowledgeArgs decodes the model's arguments for a knowledge tool into
// req, a *plexon.KnowledgeSearchRequest or a *plexon.KnowledgeReadRequest, and
// answers the sentence the model reads when they do not decode, or "".
//
// The members runKnowledge overwrites are dropped first (a search's stores,
// a read's store when it has no ref), so a value of the wrong type there
// costs the model nothing. Arguments that are JSON but still do not fit the
// tool get a sentence that names what the tool takes, not the one for
// arguments that are not JSON.
func decodeKnowledgeArgs(call plexon.ToolCall, req any) string {
	raw := strings.TrimSpace(call.Function.Arguments)
	if raw == "" {
		raw = "{}"
	}
	if !json.Valid([]byte(raw)) {
		return msgBadArguments
	}
	search := call.Function.Name == plexon.KnowledgeSearchTool
	notFit := msgReadArgs
	if search {
		notFit = msgSearchArgs
	}
	var members map[string]json.RawMessage
	if json.Unmarshal([]byte(raw), &members) != nil || members == nil {
		return notFit
	}
	if search {
		delete(members, "stores")
	} else {
		var ref string
		_ = json.Unmarshal(members["ref"], &ref)
		if strings.TrimSpace(ref) == "" {
			delete(members, "store")
		}
	}
	b, _ := json.Marshal(members)
	if json.Unmarshal(b, req) != nil {
		return notFit
	}
	return ""
}

func microOf(m *plexon.KnowledgeMetered) int64 {
	if m == nil {
		return 0
	}
	return m.CostMicrocredits
}

// asJSON writes an answer as the model reads it. <, > and & stay as they are
// (json.Marshal would write > for the " > " a path is joined with): the
// text goes to the model, never into HTML, and the .NET example writes the
// same bytes.
func asJSON(v any) string {
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
	return strings.TrimSuffix(b.String(), "\n")
}

// newPassage answers a passage as the page lists it. The text is the
// company's own documents and is clipped: the list shows a taste of each
// passage, and the model read the whole of it.
func newPassage(ref, document string, path []string, key, text string) passage {
	p := passage{Ref: ref, Document: clip(document, 200), Key: clip(key, 120), Text: clip(text, 600)}
	for _, part := range path {
		p.Path = append(p.Path, clip(part, 120))
	}
	return p
}

// shelf keeps the passages one turn's knowledge tools found, each once, by
// its ref, in the order found.
type shelf struct {
	seen map[string]bool
	list []passage
}

// add keeps the passages not seen before and answers them.
func (s *shelf) add(found []passage) []passage {
	var fresh []passage
	for _, p := range found {
		if s.seen[p.Ref] {
			continue
		}
		if s.seen == nil {
			s.seen = map[string]bool{}
		}
		s.seen[p.Ref] = true
		s.list = append(s.list, p)
		fresh = append(fresh, p)
	}
	return fresh
}

// knowledgeStep words a call of a knowledge tool for the page, as toolStep
// words a web tool's call. It names the store by its name. The model wrote
// the arguments; ones that do not decode still get a sentence.
func knowledgeStep(call plexon.ToolCall, store string) string {
	store = clip(store, 60)
	var args struct {
		Query    string `json:"query"`
		Ref      string `json:"ref"`
		Document string `json:"document"`
	}
	ok := call.DecodeArguments(&args) == nil
	oneLine := func(s string, n int) string { return clip(strings.Join(strings.Fields(s), " "), n) }
	switch {
	case call.Function.Name == plexon.KnowledgeSearchTool && ok && oneLine(args.Query, 80) != "":
		return "Searching " + store + ` for "` + oneLine(args.Query, 80) + `"`
	case call.Function.Name == plexon.KnowledgeSearchTool:
		return "Searching " + store
	case ok && strings.TrimSpace(args.Ref) != "":
		return "Reading more of " + store
	case ok && oneLine(args.Document, 80) != "":
		return "Reading " + oneLine(args.Document, 80) + " in " + store
	case ok:
		return "Listing the documents in " + store
	default:
		return "Reading " + store
	}
}

// inCallStep words for the page what the knowledge field of a call did, as
// knowledgeStep words a call of a knowledge tool: the passages Plexon handed
// the model with the question, none, or a search that could not run. The
// page lists no passage for it: the field's answer names passages and holds
// none of their text. A message with nothing to search for (no_query) gets no
// line: no store failed, and the turn never asks on one today.
func inCallStep(k *plexon.KnowledgeUsage, store string) string {
	store = clip(store, 60)
	switch n := len(k.Passages); {
	case k.Reason == plexon.KnowledgeReasonNoQuery:
		return ""
	case !k.Served:
		return store + " could not be searched"
	case n == 0:
		return "Found no passage in " + store + " for the question"
	case n == 1:
		return "Read 1 passage from " + store
	default:
		return fmt.Sprintf("Read %d passages from %s", n, store)
	}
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
//
// A page's title and site name come from the page itself, so the list under
// a reply could show a link whose words hide where it goes. The site shown
// therefore always names the address's host: the host alone when the page
// gave no site name, and the site name followed by the host when they
// differ. A title is clipped, so a page cannot fill the list with it.
func (c *citer) add(src []plexon.Source) []source {
	var fresh []source
	for _, s := range src {
		u, ok := webURL(s.URL)
		if _, seen := c.seen[s.URL]; seen || !ok {
			continue
		}
		if c.seen == nil {
			c.seen = map[string]int{}
		}
		c.seen[s.URL] = len(c.found)
		r := source{Title: clip(s.Title, 120), URL: s.URL, Site: siteLabel(s.SiteName, u)}
		c.found = append(c.found, r)
		fresh = append(fresh, r)
	}
	return fresh
}

// siteLabel answers what the list shows beside a link: the address's host,
// after the name the page gives itself when that is something else. A page
// chooses its own name and title, so the host is always there: the reader
// sees where the link goes whatever the page calls itself.
func siteLabel(name string, u *url.URL) string {
	host := u.Hostname()
	if name == "" || name == host {
		return host
	}
	return clip(name, 60) + ", " + host
}

// cite answers the number of the citation's mark, placed at the offset at, 0
// for none, and the source with its number when this is its first citation.
// A page among the results keeps the title and site the search gave it. One
// that was never found is shown by its host, its title cut like any other.
func (c *citer) cite(cit plexon.Citation, at int) (n int, first *source) {
	u, ok := webURL(cit.URL)
	if !ok {
		return 0, nil
	}
	n, ok = c.numbers[cit.URL]
	if !ok {
		if c.numbers == nil {
			c.numbers = map[string]int{}
		}
		n = len(c.cited) + 1
		c.numbers[cit.URL] = n
		s := source{N: n, Title: clip(cit.Title, 120), URL: cit.URL, Site: siteLabel("", u)}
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

// textOnly answers the history as words alone, for a one-call turn: no tool
// results, an answer that called tools keeps its words only, and every kept
// answer goes without its reasoning. The session still keeps the whole
// history, since a later turn with tools needs it.
//
// Measured: a one-call turn whose history held tool calls and their results
// searched in 7 of 20 tries; the same history as words alone searched in 10
// of 10.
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

// noAnswerError is a turn whose calls all succeeded and still ended with
// nothing to show: an empty reply, or a model that asked for tools after it
// was told to answer. The connection was fine, so the customer must not read
// that it was lost.
type noAnswerError string

func (e noAnswerError) Error() string { return string(e) }

// customerMessage picks the sentence a customer reads. Plexon's own message
// is written for a developer and names credits and keys, so it goes to the
// log and never to the page.
func customerMessage(err error) string {
	if _, ok := errors.AsType[noAnswerError](err); ok {
		return "The assistant could not answer that. Try again in a few minutes."
	}
	var pe *plexon.Error
	if !errors.As(err, &pe) {
		return "The connection was lost. Try again."
	}
	switch {
	case pe.Key == plexon.KeyContextWindowExceeded:
		return "This conversation has grown too long. Start a new one."
	case pe.Status == http.StatusTooManyRequests:
		// Every model was busy. A stream's frame says so with kind
		// processing_failed, or with no kind from a server before that
		// change; the status is the same either way.
		return "The assistant is busy. Try again in a moment."
	case pe.Key == plexon.KeyProcessingFailed,
		// The same failure as a stream's error frame from a server that
		// does not name its kind yet: Plexon could not get an answer out
		// of the model this time.
		pe.InStream && pe.Key == "" && (pe.Status == 0 || pe.Status >= 500):
		return "The assistant could not answer that. Try again in a few minutes."
	case pe.Key == plexon.KeyCreditsInUse, pe.Retryable():
		return "The assistant is busy. Try again in a moment."
	default:
		// Out of credits, a revoked key, a disabled account: the shop's
		// problem to fix, not the customer's.
		return "The assistant is not available right now. Call the shop on 555 0142."
	}
}

// options are the program's flags.
type options struct {
	key, addr, base, knowledge *string
	web                        *bool
}

// defineFlags defines the program's flags on fl. The key, the store, the
// address and the server default to environment variables, so a deployment
// can keep the key out of its command line. -web has no variable: the web is
// switched on where the server starts.
//
// The key and the store are read from the environment after the flags are
// parsed (fromEnv), not as the flags' defaults: -h prints every default, and
// the usage text must never show the company key.
func defineFlags(fl *flag.FlagSet) options {
	return options{
		key:       fl.String("key", "", "your company key, plx_c_... (default $PLEXON_COMPANY_KEY)"),
		addr:      fl.String("addr", envOr("ADDR", "localhost:8090"), "the address this server listens on"),
		base:      fl.String("server", envOr("PLEXON_BASE_URL", plexon.DefaultBaseURL), "the Plexon server"),
		web:       fl.Bool("web", false, "let the help desk search the web and read links (each search or page read costs credits)"),
		knowledge: fl.String("knowledge", "", "let the help desk search and read this knowledge store of the company, by its id, slug or alias (each search or read costs credits; default $PLEXON_KNOWLEDGE_STORE)"),
	}
}

// fromEnv fills the flags left empty from their environment variables.
func (o options) fromEnv() {
	if *o.key == "" {
		*o.key = os.Getenv("PLEXON_COMPANY_KEY")
	}
	if *o.knowledge == "" {
		*o.knowledge = os.Getenv("PLEXON_KNOWLEDGE_STORE")
	}
}

func main() {
	opts := defineFlags(flag.CommandLine)
	flag.Parse()
	opts.fromEnv()
	key, addr, base, web, knowledge := opts.key, opts.addr, opts.base, opts.web, opts.knowledge

	if !strings.HasPrefix(*key, "plx_c_") {
		fmt.Fprintln(os.Stderr, "A company key is needed: -key plx_c_... or PLEXON_COMPANY_KEY.")
		flag.Usage()
		os.Exit(2)
	}
	client := plexon.New(*key, plexon.WithBaseURL(*base), plexon.WithUserAgent("company-chat-example"))
	var store *knowledgeStore
	if v := strings.TrimSpace(*knowledge); v != "" {
		var err error
		if store, err = findStore(client, v); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		log.Printf("Reading the knowledge store %q (%s)", store.Name, store.Slug)
	}
	srv := &http.Server{Addr: *addr, Handler: newServer(client, *web, store), ReadHeaderTimeout: 10 * time.Second}
	log.Printf("Crumb & Kettle help desk on http://%s", *addr)
	log.Fatal(srv.ListenAndServe())
}

// findStore reads the company's stores once, before the server listens, and
// answers the one value names. Listing the stores is free.
func findStore(client *plexon.Client, value string) (*knowledgeStore, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	k, err := client.KnowledgeStores(ctx)
	if err != nil {
		return nil, fmt.Errorf("The company's knowledge stores could not be read: %w", err)
	}
	return pickStore(k.Stores, value)
}

func envOr(name, def string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return def
}
