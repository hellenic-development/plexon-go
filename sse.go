package plexon

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"iter"
	"net/http"
	"strings"
	"sync/atomic"
	"time"
)

// sseReader reads the server's event stream: "data:" lines, events separated
// by a blank line, ":" comment lines as keep-alives, "data:[DONE]" at the end
// of a stream that finished well. It sets no cap on a line, because one slice
// of a song is a long base64 string.
type sseReader struct {
	br *bufio.Reader
}

func newSSEReader(r io.Reader) *sseReader {
	return &sseReader{br: bufio.NewReaderSize(r, 64<<10)}
}

// next answers the data of the next event. done is true at the closing
// marker. An input that ends anywhere else answers [ErrStreamCut].
func (r *sseReader) next() (data []byte, done bool, err error) {
	have := false
	for {
		line, rerr := r.br.ReadBytes('\n')
		whole := len(line) > 0 && line[len(line)-1] == '\n'
		line = bytes.TrimRight(line, "\r\n")
		if rerr != nil && !whole && len(line) > 0 && !isDoneLine(line) {
			// The input stopped in the middle of a line: half an event.
			return nil, false, cutError(rerr)
		}
		if len(line) > 0 {
			switch {
			case line[0] == ':':
				// keep-alive
			case bytes.HasPrefix(line, []byte("data:")):
				v := bytes.TrimPrefix(line[5:], []byte(" "))
				if have {
					data = append(data, '\n')
				}
				data = append(data, v...)
				have = true
			}
		} else if rerr == nil && have {
			break
		}
		if rerr != nil {
			if !errors.Is(rerr, io.EOF) || !have {
				return nil, false, cutError(rerr)
			}
			break
		}
	}
	if string(data) == "[DONE]" {
		return nil, true, nil
	}
	return data, false, nil
}

// isDoneLine reports the closing marker's line, with or without the space.
func isDoneLine(line []byte) bool {
	rest, ok := bytes.CutPrefix(line, []byte("data:"))
	return ok && string(bytes.TrimPrefix(rest, []byte(" "))) == "[DONE]"
}

// cutError answers [ErrStreamCut] for an input that stopped early, keeping
// the transport's own error, when there was one, in the message.
func cutError(err error) error {
	if err == nil || errors.Is(err, io.EOF) {
		return ErrStreamCut
	}
	return fmt.Errorf("%w: %v", ErrStreamCut, err)
}

// idleBody is a response body that gives up when a read has waited for d
// with nothing arriving. Giving up cancels the request, and the failed read
// is then reported as [ErrIdleTimeout] by the stream.
//
// The clock runs only while a read is waiting. Time the caller spends between
// two reads, with events already there for it, is not the server's silence.
type idleBody struct {
	rc     io.ReadCloser
	d      time.Duration
	timer  *time.Timer
	fired  atomic.Bool
	cancel context.CancelFunc
}

func newIdleBody(rc io.ReadCloser, d time.Duration, cancel context.CancelFunc) *idleBody {
	b := &idleBody{rc: rc, d: d, cancel: cancel}
	if d > 0 {
		b.timer = time.AfterFunc(d, func() {
			b.fired.Store(true)
			cancel()
		})
		b.timer.Stop()
	}
	return b
}

func (b *idleBody) Read(p []byte) (int, error) {
	if b.timer != nil {
		b.timer.Reset(b.d)
		defer b.timer.Stop()
	}
	return b.rc.Read(p)
}

func (b *idleBody) Close() error {
	if b.timer != nil {
		b.timer.Stop()
	}
	b.cancel()
	return b.rc.Close()
}

// Stream is a call that answers in events. Read it with Next and Event, or
// range over All, and always Close it:
//
//	s, err := acct.ChatStream(ctx, req)
//	if err != nil { ... }
//	defer s.Close()
//	for s.Next() {
//		ev := s.Event()
//	}
//	if err := s.Err(); err != nil { ... }
//
// A Stream is not safe for concurrent use.
type Stream[E any] struct {
	ctx    context.Context
	body   *idleBody
	sse    *sseReader
	decode func(typ string, data []byte) (E, bool, error)
	// atEnd, when set, runs once after the closing marker and may answer
	// one last event.
	atEnd func() (E, bool)

	queue []E
	cur   E
	err   error
	done  bool
	// complete is set when the answer ended whole: the closing marker was
	// read, or it came as one whole body. A stream closed before its end is
	// done but not complete.
	complete     bool
	marketplaces []string
}

// openStream sends the request and wraps its event stream. decode turns one
// event into an E; it answers false for an event the caller has no use for.
func openStream[E any](ctx context.Context, a *Account, path string, body any, decode func(string, []byte) (E, bool, error)) (*Stream[E], *http.Response, error) {
	if a.err != nil {
		return nil, nil, a.err
	}
	sctx, cancel := context.WithCancel(ctx)
	resp, err := a.c.send(sctx, request{method: http.MethodPost, path: path, header: a.header(), body: body, stream: true})
	if err != nil {
		cancel()
		return nil, nil, err
	}
	s := &Stream[E]{ctx: ctx, decode: decode, marketplaces: marketplaces(resp.Header)}
	s.body = newIdleBody(resp.Body, a.c.idle, cancel)
	s.sse = newSSEReader(s.body)
	return s, resp, nil
}

// isEventStream reports whether the answer is an event stream. Chat answers
// plain JSON to a streamed request in some modes.
func isEventStream(resp *http.Response) bool {
	return strings.HasPrefix(strings.ToLower(resp.Header.Get("Content-Type")), "text/event-stream")
}

// Next reads the next event. It answers false at the end of the stream or on
// an error; Err tells which.
func (s *Stream[E]) Next() bool {
	if len(s.queue) > 0 {
		s.cur, s.queue = s.queue[0], s.queue[1:]
		return true
	}
	if s.done || s.err != nil {
		return false
	}
	for {
		data, done, err := s.sse.next()
		if err != nil {
			s.fail(err)
			return false
		}
		if done {
			s.done, s.complete = true, true
			s.body.Close()
			if s.atEnd != nil {
				if ev, ok := s.atEnd(); ok {
					s.cur = ev
					return true
				}
			}
			return false
		}
		var head struct {
			Type string `json:"type"`
		}
		if err := json.Unmarshal(data, &head); err != nil {
			s.fail(fmt.Errorf("plexon: an event that is not JSON: %w", err))
			return false
		}
		if head.Type == "error" {
			s.fail(errorFromEvent(data))
			return false
		}
		ev, ok, err := s.decode(head.Type, data)
		if err != nil {
			s.fail(fmt.Errorf("plexon: decode %s event: %w", head.Type, err))
			return false
		}
		if ok {
			s.cur = ev
			return true
		}
	}
}

func (s *Stream[E]) fail(err error) {
	var e *Error
	switch {
	case errors.As(err, &e):
	case s.body.fired.Load():
		err = ErrIdleTimeout
	case s.ctx.Err() != nil:
		err = s.ctx.Err()
	}
	s.err = err
	s.body.Close()
}

// Event answers the event the last Next read.
func (s *Stream[E]) Event() E { return s.cur }

// Err answers why the stream stopped: nil after a complete stream or after
// your own Close, an [*Error] the server sent, [ErrStreamCut] (a lost
// connection included), [ErrIdleTimeout], the context's error, or an error
// about an event that could not be read.
func (s *Stream[E]) Err() error { return s.err }

// Close ends the call. Closing a stream that is still running does not stop
// a paid call on the server: it is finished and charged. To stop a Next that
// is waiting in another goroutine, cancel the call's context instead.
func (s *Stream[E]) Close() error {
	s.done = true
	return s.body.Close()
}

// Marketplaces answers the marketplaces the call was served with, from the
// X-Plexon-Marketplaces header: nil when the server sent none.
func (s *Stream[E]) Marketplaces() []string { return s.marketplaces }

// All ranges over the events. The stream is closed when the loop ends. The
// error, when there is one, comes as the last pair with a zero event.
func (s *Stream[E]) All() iter.Seq2[E, error] {
	return func(yield func(E, error) bool) {
		defer s.Close()
		for s.Next() {
			if !yield(s.cur, nil) {
				return
			}
		}
		if s.err != nil {
			var zero E
			yield(zero, s.err)
		}
	}
}
