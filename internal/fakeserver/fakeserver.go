// Package fakeserver is a stand-in for the Plexon server in tests. A test
// scripts the answer of each route, with the wire shapes the API page shows,
// and reads back the requests the client sent.
package fakeserver

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// Request is one request the fake received.
type Request struct {
	Method string
	Path   string
	Query  string
	Header http.Header
	Body   []byte
}

// JSON decodes the request's body into a generic value.
func (r Request) JSON(t testing.TB) map[string]any {
	t.Helper()
	var v map[string]any
	if err := json.Unmarshal(r.Body, &v); err != nil {
		t.Fatalf("request body is not a JSON object: %v\n%s", err, r.Body)
	}
	return v
}

// Server is the fake. Routes are keyed by "METHOD /path".
type Server struct {
	*httptest.Server
	t testing.TB

	mu       sync.Mutex
	routes   map[string][]http.HandlerFunc
	requests []Request
}

// New starts a fake that is closed when the test ends. A request to a route
// with no script fails the test.
func New(t testing.TB) *Server {
	s := &Server{t: t, routes: map[string][]http.HandlerFunc{}}
	s.Server = httptest.NewServer(http.HandlerFunc(s.serve))
	t.Cleanup(s.Server.Close)
	return s
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	key := r.Method + " " + r.URL.Path
	s.mu.Lock()
	s.requests = append(s.requests, Request{Method: r.Method, Path: r.URL.Path, Query: r.URL.RawQuery, Header: r.Header.Clone(), Body: body})
	hs := s.routes[key]
	var h http.HandlerFunc
	switch len(hs) {
	case 0:
	case 1:
		h = hs[0]
	default:
		h, s.routes[key] = hs[0], hs[1:]
	}
	s.mu.Unlock()
	if h == nil {
		s.t.Errorf("fakeserver: no script for %s", key)
		http.Error(w, "no script", http.StatusTeapot)
		return
	}
	// The body was read above; a script that answers by what was asked
	// reads it again.
	r.Body = io.NopCloser(bytes.NewReader(body))
	h(w, r)
}

// On scripts a route. Several scripts for one route answer in order, and the
// last one keeps answering.
func (s *Server) On(route string, hs ...http.HandlerFunc) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.routes[route] = append(s.routes[route], hs...)
}

// Requests answers every request received so far.
func (s *Server) Requests() []Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Request(nil), s.requests...)
}

// Last answers the newest request.
func (s *Server) Last() Request {
	s.t.Helper()
	rs := s.Requests()
	if len(rs) == 0 {
		s.t.Fatal("fakeserver: no request was received")
	}
	return rs[len(rs)-1]
}

// JSON answers a status and a JSON body, with optional "Name: value" headers.
func JSON(status int, body string, headers ...string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		setHeaders(w, headers)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		io.WriteString(w, body)
	}
}

// Text answers a status and a plain text body.
func Text(status int, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		w.WriteHeader(status)
		io.WriteString(w, body)
	}
}

// Error answers Plexon's error body.
func Error(status int, key, message string, headers ...string) http.HandlerFunc {
	b, _ := json.Marshal(map[string]any{"error": key, "message": message, "code": status})
	return JSON(status, string(b), headers...)
}

// ErrorWith answers Plexon's error body with more fields beside the key, the
// message and the code, such as the company_limit and resets_at of a refusal.
func ErrorWith(status int, key, message string, fields map[string]any, headers ...string) http.HandlerFunc {
	body := map[string]any{"error": key, "message": message, "code": status}
	maps.Copy(body, fields)
	b, _ := json.Marshal(body)
	return JSON(status, string(b), headers...)
}

// Stream answers an event stream. Each line is written as it is given, with
// the blank line that ends an event after it: a "data:..." line, or a
// ": comment". Nothing is added at the end, so a script that leaves out
// "data:[DONE]" is a stream that was cut.
func Stream(lines ...string) http.HandlerFunc {
	return StreamWith(nil, lines...)
}

// StreamWith is Stream with response headers and a hook that runs after the
// lines are written and before the handler returns, such as a wait.
func StreamWith(after func(r *http.Request), lines ...string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("X-Plexon-Marketplaces", "alpha,beta")
		w.WriteHeader(http.StatusOK)
		f, _ := w.(http.Flusher)
		for _, l := range lines {
			fmt.Fprintf(w, "%s\n\n", l)
			if f != nil {
				f.Flush()
			}
		}
		if after != nil {
			after(r)
		}
	}
}

func setHeaders(w http.ResponseWriter, headers []string) {
	for _, h := range headers {
		if k, v, ok := strings.Cut(h, ":"); ok {
			w.Header().Set(strings.TrimSpace(k), strings.TrimSpace(v))
		}
	}
}
