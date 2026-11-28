package plexon

import (
	"slices"
	"sync"
)

// Conversation holds the history of one chat. The server keeps none, so
// something on your side must: this is the smallest thing that does. It is
// safe for concurrent use.
//
// A turn that fails should leave no trace. Take a mark before adding the
// user's message and go back to it when the call fails:
//
//	mark := conv.Len()
//	conv.Add(plexon.UserText(text))
//	resp, err := acct.Chat(ctx, plexon.ChatRequest{Messages: conv.Messages()})
//	if err != nil {
//		conv.Truncate(mark)
//		return err
//	}
//	conv.Add(resp.Message())
type Conversation struct {
	mu   sync.Mutex
	msgs []Message
}

// Add appends messages.
func (c *Conversation) Add(msgs ...Message) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.msgs = append(c.msgs, msgs...)
}

// Messages answers a copy of the history, ready for [ChatRequest.Messages].
func (c *Conversation) Messages() []Message {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.msgs)
}

// Len answers how many messages the history holds.
func (c *Conversation) Len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.msgs)
}

// Truncate drops every message after the first n.
func (c *Conversation) Truncate(n int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if n < 0 {
		n = 0
	}
	if n < len(c.msgs) {
		clear(c.msgs[n:])
		c.msgs = c.msgs[:n]
	}
}

// Reset empties the history.
func (c *Conversation) Reset() { c.Truncate(0) }
