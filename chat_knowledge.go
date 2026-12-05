package plexon

import "slices"

// KnowledgeAsk asks the server to search your company's knowledge stores for
// the question of a chat call and to hand the passages it finds to the model
// with that question ([ChatRequest.Knowledge]).
//
// The passages are added after the question, on the turn's last user message,
// and never kept in the conversation: nothing comes back for you to send
// again, and the server searches again on every call that carries the ask, a
// call that gives a tool's result back included. The model can still hold the
// two knowledge tools beside it ([Account.HostedTools]), so a question the
// passages do not answer falls back to a search of its own.
//
// It costs 0.1 credit, inside that call's [ChatResponse.Metered], and only
// when the search was served and the turn was answered.
// [ChatResponse.Knowledge] says what was found. The fee is charged once per
// question, on every call that is not a tool-cycle continuation: a call is a
// continuation when a tool message follows its last user message, and it
// searches again for free. A call that ends on a prefilled assistant message
// pays. A tool cycle that your own code ends with a user-role instruction pays
// again on that call, and the passages then follow that instruction, so send
// Query with the question on such a call or leave Knowledge out of it.
//
// When Query is empty and the turn's last user message has no text (a picture
// alone), nothing is searched: the turn is served, Knowledge comes back not
// served with [KnowledgeReasonNoQuery], and no fee is charged.
//
// The ask needs a company key. The server refuses it with a
// [KeyValidationError] (400), before anything is spent, on a call made with a
// user key, on a [ModeSummarizer] call, beside [ChatRequest.WebTools], on a
// call with no user message, on a call that makes a picture, with a blank store
// name, with a value out of range, and when the stores to search are more, or
// larger, than one search holds (also when Stores is left out on a company
// with more than 16 stores). A store your company does not have is refused
// with [KeyKnowledgeStoreNotFound] (404); a store made in the last minute can
// still answer 404 from another instance, so try again. The library checks
// none of this: the server's sentence is the one to show.
type KnowledgeAsk struct {
	// Stores are store ids, slugs or aliases, at most 16, sent as given. A
	// blank name is refused with a [KeyValidationError]. Left empty, the
	// server searches every store of your company, so set it from a value you
	// have checked: an empty list never narrows the search.
	Stores []string `json:"stores,omitempty"`
	// Query is what to search for. Left empty, the server searches for the
	// text of the turn's last user message. A message with no text needs it
	// for a search to run.
	Query string `json:"query,omitempty"`
	// MaxResults caps the passages, 1 to 20. Zero leaves the server's 6.
	MaxResults int `json:"max_results,omitempty"`
	// MaxChars caps the passage text handed to the model, 500 to 20,000
	// characters. Zero leaves the server's 6,000. The best passage is always
	// handed over, even when it alone is longer.
	MaxChars int `json:"max_chars,omitempty"`
}

// KnowledgeReason says why a [KnowledgeUsage] was not served. The server may
// add a reason; an unknown one is still delivered.
type KnowledgeReason string

const (
	// KnowledgeUnavailable is a fault on the server: the store could not be
	// read. The turn was answered without the passages, and no fee was
	// charged.
	KnowledgeUnavailable KnowledgeReason = "unavailable"
	// KnowledgeBusy means the search ran out of its time (20 seconds). The
	// turn was answered without the passages, and no fee was charged.
	KnowledgeBusy KnowledgeReason = "busy"
	// KnowledgeReasonNoQuery means nothing was searched because
	// [KnowledgeAsk.Query] is empty and the turn's last user message has no
	// text (a picture alone). The turn was served, and no fee was charged.
	KnowledgeReasonNoQuery KnowledgeReason = "no_query"
)

// KnowledgeUsage is what a chat call that asked for knowledge
// ([ChatRequest.Knowledge]) found and handed to the model. It is nil on a
// call that did not ask.
type KnowledgeUsage struct {
	// Served is true when the search ran, also when it found nothing
	// (Passages is then empty, and the fee still applies). False means the
	// search could not run: Reason says why, the turn was answered without
	// passages, and no fee was charged.
	Served bool `json:"served"`
	// Passages are the passages handed to the model, best first.
	Passages []KnowledgeUsagePassage `json:"passages"`
	// Chars counts the characters of passage text handed to the model.
	Chars int `json:"chars"`
	// Reason is set only when Served is false.
	Reason KnowledgeReason `json:"reason,omitempty"`
}

// KnowledgeUsagePassage is one passage a chat call handed to the model.
type KnowledgeUsagePassage struct {
	// Ref names the passage for [Account.KnowledgeRead]. It stops working
	// when its document changes.
	Ref string `json:"ref"`
	// Store is the store's slug.
	Store    string `json:"store"`
	Document string `json:"document"`
	// Path is the headings above the passage.
	Path []string `json:"path"`
	// Chars counts the characters of the passage's text.
	Chars int `json:"chars"`
}

// copyKnowledge answers a deep copy of k, nil for nil.
func copyKnowledge(k *KnowledgeUsage) *KnowledgeUsage {
	if k == nil {
		return nil
	}
	c := *k
	if k.Passages != nil {
		c.Passages = make([]KnowledgeUsagePassage, len(k.Passages))
		for i, p := range k.Passages {
			p.Path = slices.Clone(p.Path)
			c.Passages[i] = p
		}
	}
	return &c
}
