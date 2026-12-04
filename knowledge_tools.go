package plexon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// The two hosted tools that read a company's knowledge stores: the
// documents it uploaded or imported (see [Client.KnowledgeStores]).
// [Account.KnowledgeSearch] and [Account.KnowledgeRead] call them for you;
// the names are for offering the tools to a model, or for
// [Account.CallHostedTool] and [Account.RunToolCall].
const (
	KnowledgeSearchTool = "plexon_knowledge_search"
	KnowledgeReadTool   = "plexon_knowledge_read"
)

// KnowledgeMetered is what one served call of a knowledge tool cost. It is
// not the [Metered] of a chat answer, and it is not one to decode into: it
// has one member, because the answer is written before the debit and the
// balance after it is not known yet. A refusal carries none.
type KnowledgeMetered struct {
	// CostMicrocredits is the cost, a million to the credit: 100,000, which
	// is 0.1 credit, today. It is the amount of the row the call wrote to
	// the account's history.
	CostMicrocredits int64 `json:"cost_microcredits"`
}

// Credits answers the cost in credits, such as 0.1. It answers 0 on a nil
// KnowledgeMetered, which is what an answer with no charge on it carries.
func (m *KnowledgeMetered) Credits() float64 {
	if m == nil {
		return 0
	}
	return float64(m.CostMicrocredits) / 1e6
}

// KnowledgeSearchRequest is a search of the company's stores. A member left
// at its zero value is not sent, and the server's default applies.
type KnowledgeSearchRequest struct {
	// Query is what to look for: a standalone question or phrase that names
	// the thing asked about, in the language the documents are written in.
	// Required. The server reads its first 2,000 characters.
	Query string `json:"query"`
	// Queries are up to 4 other wordings of the same question: synonyms,
	// the terms a document would use, a translation. More than 4 are cut.
	Queries []string `json:"queries,omitempty"`
	// Stores are the stores to search, each by its id, slug or alias, at
	// most 16, and fewer when they are large. Empty searches every store of
	// the company, which works only while it has 16 or fewer. They are sent
	// as you give them. Code that builds this list from a filter must not
	// send it empty by accident: an empty list is every store, not none.
	Stores []string `json:"stores,omitempty"`
	// MaxResults is how many passages to return, 1 to 20. Zero is the
	// server's default, 6; more than 20 reads as 20.
	MaxResults int `json:"max_results,omitempty"`
}

// KnowledgeHit is one passage a search found.
type KnowledgeHit struct {
	// Ref names the passage for [Account.KnowledgeRead]. Copy it whole. It
	// stops working when its document changes.
	Ref string `json:"ref"`
	// Store is the slug of the store the passage is in.
	Store string `json:"store"`
	// Document is the document the passage is in, to hand back as it is in
	// [KnowledgeReadRequest.Document].
	Document string `json:"document"`
	// Path is where the passage sits, outermost first: the file's title,
	// then a sheet or page, then the headings above it.
	Path []string `json:"path"`
	// Key is the passage's own label, such as a term it defines or the row
	// it is. Often empty.
	Key string `json:"key,omitempty"`
	// Text is the passage's text, cut at 4,000 characters; Truncated then
	// says so, and a read of Ref gives all of it.
	Text string `json:"text"`
	// Score is how well the passage matches, higher is better, with three
	// significant digits. Compare it only with the other results of the same
	// answer: a search with Queries and one without score on different
	// scales.
	Score float64 `json:"score"`
	// Match are the words of the query and its other wordings that the
	// passage holds.
	Match []string `json:"match"`
	// Similar is how many near-identical passages this one stands for.
	Similar int `json:"similar,omitempty"`
	// Truncated is true when Text was cut.
	Truncated bool `json:"truncated,omitempty"`
}

// KnowledgeSearchResult is what a search found.
type KnowledgeSearchResult struct {
	// Query is the query as it was searched: white space tidied, and at most
	// its first 2,000 characters.
	Query string `json:"query"`
	// Results are the passages found, best match first. Never nil: an empty
	// list is a search that found nothing, which is served and charged, and
	// Note then says what to try.
	Results []KnowledgeHit `json:"results"`
	// Note is set when nothing was found or the company has no stores.
	Note string `json:"note,omitempty"`
	// Metered is what the call cost.
	Metered *KnowledgeMetered `json:"metered,omitempty"`
}

// KnowledgeReadRequest says what to read. Which members are set picks one of
// five reads:
//
//   - Ref alone (with Before, After, MaxChars): the passage and the passages
//     around it, two either side when Before and After are both zero.
//   - Store and Document: the document's outline.
//   - Store, Document and Page: that page of the document's text.
//   - Store alone: the list of the store's documents.
//   - Nothing set: the list of the company's stores. A read needs no member.
//
// Page means two things: with Store and Document it is the page of the text,
// and with a list it is the page of the list, 200 entries to a page. Both
// count from 1. A member left at its zero value is not sent.
type KnowledgeReadRequest struct {
	// Ref is a ref from a search result or an outline. Send it alone, with
	// no Store, Document or Page.
	Ref string `json:"ref,omitempty"`
	// Before and After are, with Ref, how many passages either side of it to
	// return, 0 to 20 each. When both are zero the server returns 2 each.
	Before int `json:"before,omitempty"`
	After  int `json:"after,omitempty"`
	// Store is a store's id, slug or alias.
	Store string `json:"store,omitempty"`
	// Document is a document as a search result or the list names it.
	Document string `json:"document,omitempty"`
	// Page is the page of the text or of the list, from 1.
	Page int `json:"page,omitempty"`
	// MaxChars is about how many characters of text to return, 500 to
	// 20,000. Zero is the server's default, 6,000. A passage is never cut,
	// so one longer than this comes back whole. It also sets the size of a
	// page of text.
	MaxChars int `json:"max_chars,omitempty"`
}

// KnowledgePassage is one passage of a ref read.
type KnowledgePassage struct {
	// Ref names the passage.
	Ref string `json:"ref"`
	// Path is where the passage sits, outermost first.
	Path []string `json:"path"`
	// Key is the passage's own label. Often empty.
	Key string `json:"key,omitempty"`
	// Text is the passage's text, whole.
	Text string `json:"text"`
}

// KnowledgeOutlineEntry is one place in a document's outline.
type KnowledgeOutlineEntry struct {
	// Path is this place in the document, outermost first: the file's title,
	// then the sheet or page and headings.
	Path []string `json:"path"`
	// Ref is the ref of the first passage under these headings.
	Ref string `json:"ref"`
	// Chars is how many characters of text sit under these headings.
	Chars int `json:"chars"`
}

// KnowledgeDocumentEntry is one document in the list of a store.
type KnowledgeDocumentEntry struct {
	// Document is the document's name, to hand back as it is.
	Document string `json:"document"`
	// Passages is how many passages the document holds.
	Passages int `json:"passages"`
	// Chars is how many characters of text the document holds.
	Chars int `json:"chars"`
}

// KnowledgeStoreEntry is one store in the list of the company's stores.
type KnowledgeStoreEntry struct {
	// Store is the store's slug, to send as [KnowledgeReadRequest.Store] or
	// in [KnowledgeSearchRequest.Stores].
	Store string `json:"store"`
	// Name is the store's name.
	Name string `json:"name"`
	// Description is what the store holds, at most 300 characters.
	Description string `json:"description,omitempty"`
	// Documents counts the store's documents, also any that could not be
	// read.
	Documents int `json:"documents"`
	// Passages is how many passages the store holds.
	Passages int `json:"passages"`
}

// KnowledgeReadKind names which of the five reads an answer is.
type KnowledgeReadKind string

// The five kinds of read, as [KnowledgeReadResult.Kind] answers them.
const (
	KnowledgeReadPassages  KnowledgeReadKind = "passages"
	KnowledgeReadOutline   KnowledgeReadKind = "outline"
	KnowledgeReadPage      KnowledgeReadKind = "page"
	KnowledgeReadDocuments KnowledgeReadKind = "documents"
	KnowledgeReadStores    KnowledgeReadKind = "stores"
)

// KnowledgeReadResult is the answer of a read. One type answers all five
// reads, and each sets its own members:
//
//   - passages: Store, Document, Passages (in document order), and Truncated
//     with Note when passages around the ref were left out to stay within
//     MaxChars.
//   - outline: Store, Document, Outline and Pages (how many pages of text the
//     document has at this MaxChars); Truncated, Total and Note when the
//     outline was cut at its first 200 entries.
//   - page: Store, Document, Page, Pages and Text. The text holds each
//     passage's path joined by " > " on a line above it.
//   - documents: Store, Documents, Total, and Note when more pages of the
//     list follow or the store has nothing to read.
//   - stores: Stores, Total, and Note when more pages follow or the company
//     has no stores.
//
// The list of the answer's own kind is never nil, an empty one included;
// the others are nil.
type KnowledgeReadResult struct {
	Store     string                   `json:"store,omitempty"`
	Document  string                   `json:"document,omitempty"`
	Passages  []KnowledgePassage       `json:"passages,omitzero"`
	Outline   []KnowledgeOutlineEntry  `json:"outline,omitzero"`
	Pages     int                      `json:"pages,omitempty"`
	Page      int                      `json:"page,omitempty"`
	Text      string                   `json:"text,omitempty"`
	Documents []KnowledgeDocumentEntry `json:"documents,omitzero"`
	Stores    []KnowledgeStoreEntry    `json:"stores,omitzero"`
	// Total is, for a list or an outline that was cut, how many entries
	// there are in all.
	Total int `json:"total,omitempty"`
	// Truncated is true when passages or outline entries were left out.
	Truncated bool `json:"truncated,omitempty"`
	// Note says what to do about a cut answer, which page of a list comes
	// next, or why a list is empty.
	Note string `json:"note,omitempty"`
	// Metered is what the call cost.
	Metered *KnowledgeMetered `json:"metered,omitempty"`
}

// Kind answers which of the five reads the answer is, by the member it
// holds, or "" for a nil result or one that holds none. An outline also
// carries Pages, so a page is told from it by Page or Text.
func (r *KnowledgeReadResult) Kind() KnowledgeReadKind {
	switch {
	case r == nil:
		return ""
	case r.Passages != nil:
		return KnowledgeReadPassages
	case r.Outline != nil:
		return KnowledgeReadOutline
	case r.Documents != nil:
		return KnowledgeReadDocuments
	case r.Stores != nil:
		return KnowledgeReadStores
	case r.Page > 0 || r.Text != "":
		return KnowledgeReadPage
	}
	return ""
}

// KnowledgeSearch searches the company's knowledge stores and answers the
// passages that match best.
//
// It costs 0.1 credit for each served answer, a search that found nothing
// included; [KnowledgeSearchResult.Metered] says so. A refusal costs nothing.
// It reads the stores of the company whose key made the client, so call it on
// an [Account] of a company client. On an account of a user key ([Client.Self])
// the call is still sent: a user on a pay as you go plan gets, free, the
// tool's answer that it takes only a company key, as a [*ToolError]; a user
// on another plan is refused before the tool with feature_not_included (403).
//
// A query that is empty or only white space is refused before anything is
// sent. A refusal of the tool (a store it does not know, too many stores) is
// a [*ToolError] with the tool's sentence; tell one from another by the
// sentence, there is no key. A refusal before the tool ran is an [*Error]
// with the key feature_not_included (403), credits_exhausted (402),
// credits_in_use (429), credits_unavailable (503) or rate_limited (429: wait
// as RetryAfter says). When the documents take too long the tool answers so
// as a [*ToolError], free, and the call can be sent again.
//
// Plexon waits up to 45 seconds for the answer, so give ctx more than that. A
// call you cancel, or one your deadline cuts, may still run to its end on
// Plexon, and it is charged when it was served.
//
// The text that comes back is the company's own documents. A model reads it
// like any text a person wrote: it can hold words meant to steer the model.
func (a *Account) KnowledgeSearch(ctx context.Context, req KnowledgeSearchRequest) (*KnowledgeSearchResult, error) {
	if strings.TrimSpace(req.Query) == "" {
		return nil, errors.New("plexon: KnowledgeSearch needs a Query")
	}
	var res KnowledgeSearchResult
	if err := a.callKnowledgeTool(ctx, KnowledgeSearchTool, req, &res); err != nil {
		return nil, err
	}
	if res.Results == nil {
		res.Results = []KnowledgeHit{}
	}
	return &res, nil
}

// KnowledgeRead reads the company's knowledge stores: the passages around a
// ref, a document's outline or a page of its text, the documents of a store,
// or the company's stores. [KnowledgeReadRequest] says which members pick
// which read, and [KnowledgeReadResult.Kind] which one came back.
//
// The fee, the company key, the refusals and the 45 seconds are those of
// [Account.KnowledgeSearch]: 0.1 credit for each served answer, an empty list
// included, and nothing for a refusal. A ref whose document was changed or
// removed is refused with a sentence that says to search again.
//
// The text that comes back is the company's own documents. A model reads it
// like any text a person wrote: it can hold words meant to steer the model.
func (a *Account) KnowledgeRead(ctx context.Context, req KnowledgeReadRequest) (*KnowledgeReadResult, error) {
	var res KnowledgeReadResult
	if err := a.callKnowledgeTool(ctx, KnowledgeReadTool, req, &res); err != nil {
		return nil, err
	}
	return &res, nil
}

// callKnowledgeTool sends args as the tool's arguments and decodes its
// structured answer into out. A served answer always carries one, so one
// without it is a decode error, never an empty result.
func (a *Account) callKnowledgeTool(ctx context.Context, tool string, args, out any) error {
	res, err := a.CallHostedTool(ctx, tool, args)
	if err != nil {
		return err
	}
	if res.IsError {
		return &ToolError{Tool: tool, Message: res.Text()}
	}
	sc := bytes.TrimSpace(res.StructuredContent)
	if len(sc) == 0 || bytes.Equal(sc, []byte("null")) {
		return fmt.Errorf("plexon: decode %s result: the answer has no structured content", tool)
	}
	if err := json.Unmarshal(sc, out); err != nil {
		return fmt.Errorf("plexon: decode %s result: %w", tool, err)
	}
	return nil
}
