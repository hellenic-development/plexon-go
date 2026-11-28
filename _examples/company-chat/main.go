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
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/hellenic-development/plexon-go"
)

//go:embed static
var staticFiles embed.FS

// The assistant's role and the shop's facts. The role replaces Plexon's
// built-in one; the facts are standing instructions that follow it.
const (
	shopRole = `You are the help desk assistant of Crumb & Kettle, a small neighbourhood bakery.
Call yourself the Crumb & Kettle assistant. Answer in short, friendly sentences of plain text, with no Markdown.
Use only the shop facts you were given. When you do not know something about the shop, say so and suggest calling the shop.`

	shopFacts = `Shop facts:
- Crumb & Kettle, 12 Mill Lane. Phone 555 0142.
- Open Monday to Saturday, 7:00 to 18:00. Closed on Sunday.
- Sourdough is baked every morning and usually sells out by 14:00.
- Cakes to order need two days of notice and are collected at the shop. There is no delivery.
- Everything is made in a kitchen that handles nuts, milk, eggs and gluten.
- A loaf of sourdough costs 6.50, a cinnamon bun 3.20, a filter coffee 2.80.`
)

const (
	cookieName    = "ck_session"
	sessionIdle   = 2 * time.Hour
	maxMessageLen = 2000
)

// session is one customer's visit: the handle Plexon knows the customer by
// and the conversation so far.
type session struct {
	handle   string
	conv     plexon.Conversation
	busy     atomic.Bool
	lastSeen atomic.Int64
}

type server struct {
	client *plexon.Client

	mu       sync.Mutex
	sessions map[string]*session
}

func newServer(client *plexon.Client) http.Handler {
	s := &server{client: client, sessions: map[string]*session{}}
	static, err := fs.Sub(staticFiles, "static")
	if err != nil {
		panic(err)
	}
	mux := http.NewServeMux()
	mux.Handle("GET /", http.FileServerFS(static))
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
	Role string `json:"role"`
	Text string `json:"text"`
}

// history answers the transcript, for a page that was reloaded.
func (s *server) history(w http.ResponseWriter, r *http.Request) {
	sess := s.session(w, r)
	lines := []line{}
	for _, m := range sess.conv.Messages() {
		lines = append(lines, line{Role: m.Role, Text: m.Content.String()})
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
// format, not Plexon's: the page needs three things and learns nothing else.
type event struct {
	Type   string  `json:"type"` // delta, done, error
	Text   string  `json:"text,omitempty"`
	Tokens int     `json:"tokens,omitempty"`
	Cost   float64 `json:"cost_credits,omitempty"`
}

// chat takes the customer's message, asks Plexon for the reply with the whole
// conversation, and passes the reply on as it is written.
func (s *server) chat(w http.ResponseWriter, r *http.Request) {
	sess := s.session(w, r)
	var in struct {
		Message string `json:"message"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "The message could not be read."})
		return
	}
	text := strings.TrimSpace(in.Message)
	switch {
	case text == "":
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Write a message first."})
		return
	case utf8.RuneCountInString(text) > maxMessageLen:
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "That message is too long. Keep it under 2,000 characters."})
		return
	}
	// One turn at a time per customer: two at once would both read the
	// same history and one reply would be lost.
	if !sess.busy.CompareAndSwap(false, true) {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "Wait for the answer to finish first."})
		return
	}
	defer sess.busy.Store(false)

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

	// The server keeps no history, so every call sends all of it. A turn
	// that fails must leave none behind: remember where it started.
	mark := sess.conv.Len()
	sess.conv.Add(plexon.UserText(text))

	// The request's context ends when the customer closes the page or
	// presses stop, and that ends the call to Plexon with it.
	stream, err := s.client.Account(sess.handle).ChatStream(r.Context(), plexon.ChatRequest{
		Messages:     sess.conv.Messages(),
		Persona:      shopRole,
		Instructions: shopFacts,
		SmallPrompt:  true,
		SessionID:    sess.handle,
		SystemInfo:   &plexon.SystemInfo{DateTime: time.Now().Format(time.DateOnly)},
	})
	if err != nil {
		sess.conv.Truncate(mark)
		log.Printf("chat for %s: %v", sess.handle, err)
		send(event{Type: "error", Text: customerMessage(err)})
		return
	}
	defer stream.Close()

	for stream.Next() {
		if ev := stream.Event(); ev.Type == plexon.ChatContent {
			send(event{Type: "delta", Text: ev.Text})
		}
	}
	reply := stream.Response()
	switch err := stream.Err(); {
	case err == nil && reply.Response == "":
		// Nothing to show and nothing worth keeping: an empty assistant
		// message in the history would confuse every later turn.
		sess.conv.Truncate(mark)
		log.Printf("chat for %s: the reply was empty", sess.handle)
		send(event{Type: "error", Text: "The assistant had no answer. Try asking in another way."})
	case err == nil:
		sess.conv.Add(reply.Message())
		done := event{Type: "done"}
		if reply.Usage != nil {
			done.Tokens = reply.Usage.TotalTokens
		}
		if reply.Metered != nil {
			done.Cost = reply.Metered.Credits()
		}
		send(done)
	case errors.Is(err, context.Canceled) && reply.Response != "":
		// The customer stopped a reply part of the way. Keep what they
		// saw, so the next turn makes sense to the model too.
		sess.conv.Add(plexon.AssistantText(reply.Response))
	default:
		sess.conv.Truncate(mark)
		log.Printf("chat for %s: %v", sess.handle, err)
		send(event{Type: "error", Text: customerMessage(err)})
	}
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
	// Each flag defaults to an environment variable, so a deployment can
	// keep the key out of its command line.
	key := flag.String("key", os.Getenv("PLEXON_COMPANY_KEY"), "your company key, plx_c_... (default $PLEXON_COMPANY_KEY)")
	addr := flag.String("addr", envOr("ADDR", "localhost:8090"), "the address this server listens on")
	base := flag.String("server", envOr("PLEXON_BASE_URL", plexon.DefaultBaseURL), "the Plexon server")
	flag.Parse()

	if !strings.HasPrefix(*key, "plx_c_") {
		fmt.Fprintln(os.Stderr, "A company key is needed: -key plx_c_... or PLEXON_COMPANY_KEY.")
		flag.Usage()
		os.Exit(2)
	}
	client := plexon.New(*key, plexon.WithBaseURL(*base), plexon.WithUserAgent("company-chat-example"))
	srv := &http.Server{Addr: *addr, Handler: newServer(client), ReadHeaderTimeout: 10 * time.Second}
	log.Printf("Crumb & Kettle help desk on http://%s", *addr)
	log.Fatal(srv.ListenAndServe())
}

func envOr(name, def string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return def
}
