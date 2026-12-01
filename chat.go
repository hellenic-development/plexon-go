package plexon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
)

// Model names a Plexon chat model.
type Model string

const (
	// ModelDefault is the general model, used when none is named.
	ModelDefault Model = "plexon-1.0"
	// ModelCode is the coding model.
	ModelCode Model = "plexon-1.0-code"
	// ModelImage makes one picture from the conversation, charged as a
	// picture and answered as Markdown. [Account.Image] is the route for
	// pictures.
	ModelImage Model = "plexon-1.0-image"
	// ModelClinical is the clinical model. It answers only when Plexon has
	// turned it on for your company; otherwise the call is refused with
	// [KeyClinicalModelNotEnabled] (403) before anything is spent.
	ModelClinical Model = "plexon-1.0-clinical"
)

// Mode is what kind of turn a chat call is.
type Mode string

const (
	// ModeAsk is a question and its answer. It is the default.
	ModeAsk Mode = "ask"
	// ModeSummarizer condenses the conversation it is sent. It always
	// answers whole, never as a stream, and carries no cost on the answer.
	ModeSummarizer Mode = "summarizer"
)

// Roles of a message. There is no system role: standing instructions go in
// [ChatRequest.Persona] or [ChatRequest.Instructions].
const (
	RoleUser      = "user"
	RoleAssistant = "assistant"
	RoleTool      = "tool"
)

// Content is what a message says: a text, or a list of parts when it also
// carries pictures.
type Content struct {
	Text  string
	Parts []ContentPart
}

// ContentPart is one part of a message that mixes text and pictures.
type ContentPart struct {
	// Type is "text" or "image_url".
	Type     string    `json:"type"`
	Text     string    `json:"text,omitempty"`
	ImageURL *ImageURL `json:"image_url,omitempty"`
}

// ImageURL is a picture in a message: a data URI ([DataURI]) or an https
// link, as JPEG, PNG, GIF or WebP.
type ImageURL struct {
	URL string `json:"url"`
}

// TextPart answers a text part.
func TextPart(text string) ContentPart { return ContentPart{Type: "text", Text: text} }

// ImagePart answers a picture part from a data URI or an https link.
func ImagePart(url string) ContentPart {
	return ContentPart{Type: "image_url", ImageURL: &ImageURL{URL: url}}
}

// IsZero reports an empty content, which is left out of the request.
func (c Content) IsZero() bool { return c.Text == "" && len(c.Parts) == 0 }

// String answers the text, with the text parts joined when there are parts.
func (c Content) String() string {
	if len(c.Parts) == 0 {
		return c.Text
	}
	var b strings.Builder
	for _, p := range c.Parts {
		b.WriteString(p.Text)
	}
	return b.String()
}

// MarshalJSON writes a string, or a list when the content has parts.
func (c Content) MarshalJSON() ([]byte, error) {
	if len(c.Parts) > 0 {
		return json.Marshal(c.Parts)
	}
	return json.Marshal(c.Text)
}

// UnmarshalJSON reads a string, a list of parts, or null.
func (c *Content) UnmarshalJSON(b []byte) error {
	b = bytes.TrimSpace(b)
	*c = Content{}
	switch {
	case len(b) == 0, bytes.Equal(b, []byte("null")):
		return nil
	case b[0] == '[':
		return json.Unmarshal(b, &c.Parts)
	}
	return json.Unmarshal(b, &c.Text)
}

// Message is one entry of a conversation.
type Message struct {
	Role    string  `json:"role"`
	Content Content `json:"content,omitzero"`
	// Name is the tool's name, on a tool message.
	Name string `json:"name,omitempty"`
	// ToolCalls are the calls of an earlier answer, sent back as received
	// on the assistant message that made them.
	ToolCalls []ToolCall `json:"tool_calls,omitempty"`
	// ToolCallID is the id of the call a tool message answers.
	ToolCallID string `json:"tool_call_id,omitempty"`
	// Reasoning and ReasoningItems are optional. When you keep the items,
	// send them back as received.
	Reasoning      string          `json:"reasoning,omitempty"`
	ReasoningItems json.RawMessage `json:"reasoning_items,omitempty"`
}

// UserText answers a user message.
func UserText(text string) Message {
	return Message{Role: RoleUser, Content: Content{Text: text}}
}

// UserParts answers a user message of text and pictures.
func UserParts(parts ...ContentPart) Message {
	return Message{Role: RoleUser, Content: Content{Parts: parts}}
}

// AssistantText answers an assistant message.
func AssistantText(text string) Message {
	return Message{Role: RoleAssistant, Content: Content{Text: text}}
}

// ToolResult answers the message that gives a tool's result back to the
// model.
func ToolResult(call ToolCall, result string) Message {
	return Message{Role: RoleTool, ToolCallID: call.ID, Name: call.Function.Name, Content: Content{Text: result}}
}

// Tool is a tool of yours the model may call. The chat route never runs a
// tool: the call comes back in the answer, your server runs it, and the next
// call sends the result ([ToolResult]).
type Tool struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	// InputSchema is a JSON Schema: a json.RawMessage, a map, or any value
	// that encodes to one. A tool whose schema cannot be read is dropped
	// by the server without a word.
	InputSchema any `json:"inputSchema"`
}

// ToolCall is the model asking for a tool.
type ToolCall struct {
	ID       string       `json:"id"`
	Type     string       `json:"type"`
	Function FunctionCall `json:"function"`
}

// FunctionCall names the tool and carries its arguments.
type FunctionCall struct {
	Name string `json:"name"`
	// Arguments is a JSON document in a string, not an object.
	Arguments string `json:"arguments"`
}

// DecodeArguments reads the call's arguments into v.
func (t ToolCall) DecodeArguments(v any) error {
	args := t.Function.Arguments
	if strings.TrimSpace(args) == "" {
		args = "{}"
	}
	return json.Unmarshal([]byte(args), v)
}

// Values of [ChatRequest.ToolChoice]. A tool's own name is also a value.
const (
	ToolChoiceAuto     = "auto"
	ToolChoiceRequired = "required"
	// ToolChoiceNone lets the model call none of the tools: it answers in
	// words. Your tools can stay in the request, so the last pass of a tool
	// loop needs no new tool list.
	ToolChoiceNone = "none"
)

// ResponseFormat asks for the answer as a JSON document that follows a JSON
// Schema (response_format). Build one with [JSONSchema].
//
// The document arrives as the ordinary reply text ([ChatResponse.Response],
// [ChatContent] events on a stream). The server does not check it against
// the schema, so parse it and check it yourself. On a call that is not
// streamed the server takes off a leading <final> marker and a code fence
// around the document; on a stream the text comes as the model writes it,
// so strip a fence yourself.
//
// The server serves a format when the model behind the call can follow one,
// and refuses it with [KeyResponseFormatUnsupported] (400) otherwise, before
// anything is spent, never answering in free text. Some models follow a
// format alone and not beside [ChatRequest.Tools]. The server also refuses, with [KeyValidationError],
// a format sent with [ChatRequest.WebTools] or on a [ModeSummarizer] call.
type ResponseFormat struct {
	// Name names the schema: 1 to 64 ASCII letters, digits, _ or -.
	Name string
	// Schema is a JSON Schema whose top level is an object. It takes what
	// [Tool.InputSchema] takes: a json.RawMessage, a map, or any value that
	// encodes to one.
	Schema any
	// Strict asks the model to follow the schema exactly. [JSONSchema] sets
	// it; set it to false after for a looser match. It is always sent.
	Strict bool
}

// JSONSchema answers a strict [ResponseFormat] for name and schema. For a
// non-strict one, set Strict to false on the result.
func JSONSchema(name string, schema any) *ResponseFormat {
	return &ResponseFormat{Name: name, Schema: schema, Strict: true}
}

// ErrInvalidResponseFormat is returned, before any request is sent, for a
// [ResponseFormat] whose name or schema the server would refuse.
var ErrInvalidResponseFormat = errors.New("plexon: a response format needs a name of 1 to 64 ASCII letters, digits, _ or -, and a schema that is a JSON object")

type responseFormatWire struct {
	Type       string `json:"type"`
	JSONSchema struct {
		Name   string          `json:"name"`
		Schema json.RawMessage `json:"schema"`
		Strict bool            `json:"strict"`
	} `json:"json_schema"`
}

// wire checks f the way the server does and answers its wire shape. The
// schema is encoded here once, so a value that cannot be encoded is refused
// before the request instead of failing inside it.
func (f *ResponseFormat) wire() (*responseFormatWire, error) {
	if !validSchemaName(f.Name) {
		return nil, fmt.Errorf("plexon: response format name %q: %w", f.Name, ErrInvalidResponseFormat)
	}
	b, err := json.Marshal(f.Schema)
	if err != nil {
		return nil, fmt.Errorf("plexon: response format schema: %v: %w", err, ErrInvalidResponseFormat)
	}
	if len(b) == 0 || b[0] != '{' {
		return nil, fmt.Errorf("plexon: response format schema is not a JSON object: %w", ErrInvalidResponseFormat)
	}
	w := &responseFormatWire{Type: "json_schema"}
	w.JSONSchema.Name, w.JSONSchema.Schema, w.JSONSchema.Strict = f.Name, b, f.Strict
	return w, nil
}

// validSchemaName reports a name that matches ^[A-Za-z0-9_-]{1,64}$.
func validSchemaName(s string) bool {
	if s == "" || len(s) > 64 {
		return false
	}
	for _, c := range []byte(s) {
		if !('a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || c == '_' || c == '-') {
			return false
		}
	}
	return true
}

// SystemInfo tells the model about the user's place and time. The model has
// no date unless you give one.
type SystemInfo struct {
	// DateTime is a date as YYYY-MM-DD. Keep it a date: a clock time would
	// change the prompt on every call and lose the prompt cache.
	DateTime string `json:"date_time,omitempty"`
	Locale   string `json:"locale,omitempty"`
	Timezone string `json:"timezone,omitempty"`
}

// Example is a worked example the model follows.
type Example struct {
	Input  string `json:"input"`
	Output string `json:"output"`
	Label  string `json:"label,omitempty"`
}

// ChatRequest is one turn of a conversation. The server keeps no history, so
// Messages is the whole conversation every time.
type ChatRequest struct {
	Messages []Message
	// Model defaults to [ModelDefault].
	Model Model
	// Mode defaults to [ModeAsk].
	Mode Mode
	// MaxTokens caps the reply, 1 to 128,000. Zero leaves the default.
	MaxTokens int
	// SessionID is optional: one stable id per conversation helps the
	// prompt cache. It must not start with "invoke_".
	SessionID string

	// Persona is your assistant's role, in place of Plexon's built-in one
	// (persona_system_prompt). Plexon's own rules still follow it, so say
	// what the assistant should call itself if that matters.
	Persona string
	// PersonaName picks one of Plexon's built-in roles. Persona replaces it.
	PersonaName string
	// PersonaRules is added after the role, as rules that also apply
	// (persona_overlay_prompt).
	PersonaRules string
	// Instructions are your standing instructions: facts, opening hours,
	// house rules (custom_system_prompts).
	Instructions string
	// SmallPrompt sends a much smaller built-in prompt, so a call costs
	// less (flags.disable_system_prompts). ResponseStyle, InputModality
	// and Examples do nothing with it.
	SmallPrompt bool
	SystemInfo  *SystemInfo

	// Tools are your tools the model may call.
	Tools []Tool
	// ToolChoice is "auto", "required", "none", or the name of one of your
	// tools. Send "required" or a name on the first turn only. "none"
	// ([ToolChoiceNone]) keeps the tools in the request and forbids a call,
	// for a last turn that must answer in words.
	ToolChoice string

	// ResponseFormat asks for the answer as a JSON document that follows a
	// schema ([JSONSchema]). Nil asks for an ordinary reply.
	ResponseFormat *ResponseFormat

	// WebTools lets the model look things up on the web for this turn. Nil,
	// or all false, asks for nothing. See [WebTools] for what each costs.
	WebTools *WebTools

	// ResponseStyle is "concise" or "detailed".
	ResponseStyle string
	// InputModality is "voice" for short replies that read well aloud.
	InputModality string
	Examples      []Example
}

// WebTools are the web tools the model may use on a turn (web_tools). The
// model decides whether to use them: a turn that asks may still answer from
// what it knows. A search answer usually cites its sources, not always.
//
// The server refuses with a validation error, before anything is spent,
// WebTools sent with [ChatRequest.Tools], WebTools on a [ModeSummarizer] call,
// and Deep without Search. [ChatRequest.ToolChoice] is ignored on a call that
// asks for web tools.
//
// A turn that asks is answered even when the model that serves it runs no web
// tools: [WebUsage.Served] is then false and the counts are zero.
//
// Turn Search and ReadURLs on together unless you have a reason not to: with
// one alone, a question that needs the other is answered in words. On a turn
// that asks for web tools, send the conversation as text only: with your own
// tool calls and their results in the history the model searches less often.
// To reach the web beside tools of your own, offer the hosted tools
// plexon_web_search and plexon_read_url instead ([Account.HostedTools]).
//
// [ChatResponse.Message] carries the reply as plain text, with no sources or
// citations. A later turn without WebTools does not know an earlier one
// searched and may withdraw that answer, so keep one setting per
// conversation. Calls with and without WebTools are cached apart. The
// README's "Searching the web" section lists the rest of what to know.
type WebTools struct {
	// Search lets the model run a search, done by a search service outside
	// Plexon. A plain search is one search and adds about two seconds.
	Search bool `json:"search,omitempty"`
	// ReadURLs reads the links in the last user message. One link per
	// message is read reliably; with several only some are, and
	// [WebUsage.Pages] and [ChatResponse.Sources] say which came through. A
	// link that cannot be read is not an error: the model says so, and the
	// attempt still counts in [WebUsage.Pages].
	ReadURLs bool `json:"read_urls,omitempty"`
	// Deep makes several searches, opens pages and finds text in them, in one
	// turn. It took 6 to 41 seconds when measured, and every result and
	// opened page is read as input, so it reads more tokens than a plain
	// search. It needs Search.
	Deep bool `json:"deep,omitempty"`
}

// copyWeb answers a copy of w, nil for nil.
func copyWeb(w *WebUsage) *WebUsage {
	if w == nil {
		return nil
	}
	c := *w
	return &c
}

// asks reports whether w asks for anything.
func (w *WebTools) asks() bool { return w != nil && (w.Search || w.ReadURLs || w.Deep) }

// WebToolName names the web tool a [WebStep] used. The server may add a
// name; an unknown one is still delivered.
type WebToolName string

const (
	// WebToolSearch is the search tool: searches, and on a deep search the
	// pages it opens and the text it finds in them.
	WebToolSearch WebToolName = "web_search"
	// WebToolReadURL reads a link of the user's message.
	WebToolReadURL WebToolName = "read_url"
)

// WebAction is what a [WebStep] did. The server may add an action; an unknown
// one is still delivered.
type WebAction string

const (
	// WebActionSearch is one search. Query holds it.
	WebActionSearch WebAction = "search"
	// WebActionOpenPage opens a page. URL holds it.
	WebActionOpenPage WebAction = "open_page"
	// WebActionFindInPage looks for a text in a page. Query holds the text,
	// and URL the page when the server knows it.
	WebActionFindInPage WebAction = "find_in_page"
	// WebActionReadLink reads a link of the user's message. URL holds it.
	WebActionReadLink WebAction = "read_link"
)

// WebStep is one step the model took on the web, as it happens. A search step
// with three queries is three steps.
type WebStep struct {
	Tool   WebToolName `json:"tool"`
	Action WebAction   `json:"action"`
	Query  string      `json:"query,omitempty"`
	URL    string      `json:"url,omitempty"`
}

// Source is a page the turn found or read. A page that was read or opened
// carries its link, with a title when the page has one, and nothing else: a
// read page can arrive as a link alone.
type Source struct {
	Title    string `json:"title,omitempty"`
	URL      string `json:"url"`
	SiteName string `json:"site_name,omitempty"`
	Snippet  string `json:"snippet,omitempty"`
}

// Citation ties a part of the reply to the page that supports it. CitedText
// is that part of the reply.
type Citation struct {
	URL       string `json:"url"`
	Title     string `json:"title,omitempty"`
	CitedText string `json:"cited_text,omitempty"`
}

// WebUsage counts what a turn did on the web. It is set only on a turn that
// asked for web tools.
type WebUsage struct {
	Searches int `json:"searches"`
	// Pages counts the pages opened or read, a link that could not be read
	// included.
	Pages int `json:"pages"`
	// Served is false when the model that answered runs no web tools: the
	// turn was answered without them, and the counts are zero.
	Served bool `json:"served"`
}

type chatWire struct {
	Flags struct {
		Mode                 Mode `json:"mode"`
		DisableSystemPrompts bool `json:"disable_system_prompts,omitempty"`
	} `json:"flags"`
	Messages []Message `json:"messages"`
	Provider struct {
		Name      string `json:"name"`
		Model     Model  `json:"model"`
		MaxTokens int    `json:"max_tokens,omitempty"`
	} `json:"provider"`
	Stream               bool        `json:"stream,omitempty"`
	SessionID            string      `json:"session_id,omitempty"`
	PersonaSystemPrompt  string      `json:"persona_system_prompt,omitempty"`
	PersonaName          string      `json:"persona_name,omitempty"`
	PersonaOverlayPrompt string      `json:"persona_overlay_prompt,omitempty"`
	CustomSystemPrompts  string      `json:"custom_system_prompts,omitempty"`
	SystemInfo           *SystemInfo `json:"system_info,omitempty"`
	MCPTools             []Tool      `json:"mcp_tools,omitempty"`
	ToolChoice           string      `json:"tool_choice,omitempty"`
	ResponseStyle        string      `json:"response_style,omitempty"`
	InputModality        string      `json:"input_modality,omitempty"`
	Examples             []Example   `json:"examples,omitempty"`
	WebTools             *WebTools   `json:"web_tools,omitempty"`
	// ResponseFormat stays the last key: the C# library sends the same body.
	ResponseFormat *responseFormatWire `json:"response_format,omitempty"`
}

func (r ChatRequest) wire(stream bool) (chatWire, error) {
	var w chatWire
	if len(r.Messages) == 0 {
		return w, errors.New("plexon: a chat request needs at least one message")
	}
	w.Flags.Mode = cmpOr(r.Mode, ModeAsk)
	w.Flags.DisableSystemPrompts = r.SmallPrompt
	w.Messages = r.Messages
	w.Provider.Name = "plexon"
	w.Provider.Model = cmpOr(r.Model, ModelDefault)
	w.Provider.MaxTokens = r.MaxTokens
	w.Stream = stream
	w.SessionID = r.SessionID
	w.PersonaSystemPrompt = r.Persona
	w.PersonaName = r.PersonaName
	w.PersonaOverlayPrompt = r.PersonaRules
	w.CustomSystemPrompts = r.Instructions
	w.SystemInfo = r.SystemInfo
	w.MCPTools = r.Tools
	w.ToolChoice = r.ToolChoice
	w.ResponseStyle = r.ResponseStyle
	w.InputModality = r.InputModality
	w.Examples = r.Examples
	if r.WebTools.asks() {
		w.WebTools = r.WebTools
	}
	if r.ResponseFormat != nil {
		f, err := r.ResponseFormat.wire()
		if err != nil {
			return w, err
		}
		w.ResponseFormat = f
	}
	return w, nil
}

func cmpOr[T comparable](v, def T) T {
	var zero T
	if v == zero {
		return def
	}
	return v
}

// Usage is the token count of a turn.
type Usage struct {
	PromptTokens        int                  `json:"prompt_tokens"`
	CompletionTokens    int                  `json:"completion_tokens"`
	TotalTokens         int                  `json:"total_tokens"`
	PromptTokensDetails *PromptTokensDetails `json:"prompt_tokens_details,omitempty"`
	// WebSearchRequests and WebFetchRequests count the searches and the pages
	// of a turn that asked for web tools, the same as [WebUsage].
	WebSearchRequests int `json:"web_search_requests,omitempty"`
	WebFetchRequests  int `json:"web_fetch_requests,omitempty"`
}

// PromptTokensDetails breaks the prompt's tokens down.
type PromptTokensDetails struct {
	// CachedTokens is the part of the prompt served from cache, which
	// costs less.
	CachedTokens int `json:"cached_tokens"`
}

// ChatResponse is the answer to a turn.
type ChatResponse struct {
	Success bool `json:"success"`
	// Response is the reply, with the app's end-of-answer marker removed.
	Response  string     `json:"response"`
	Reasoning string     `json:"reasoning,omitempty"`
	ToolCalls []ToolCall `json:"tool_calls,omitempty"`
	Usage     *Usage     `json:"usage,omitempty"`
	// Metered is the charge. It is nil on a summarizer answer and on a
	// stream that was cut before its last events.
	Metered        *Metered        `json:"metered,omitempty"`
	ReasoningItems json.RawMessage `json:"reasoning_items,omitempty"`
	// ContextWindow is how many tokens of conversation the model can read
	// at once. Compare it with Usage.PromptTokens to know when to condense
	// a long conversation ([ModeSummarizer]) before it is refused.
	ContextWindow int `json:"context_window,omitempty"`

	// Sources are the pages a turn with [WebTools] found or read, each
	// address once, in the order they were first seen.
	Sources []Source `json:"sources,omitempty"`
	// Citations tie parts of the reply to their pages, in reply order.
	Citations []Citation `json:"citations,omitempty"`
	// Web is nil on a turn that did not ask for web tools. After a stream
	// that was cut it holds the counts of the last usage event that arrived,
	// which for a turn cut early are the first event's zeros.
	Web *WebUsage `json:"web,omitempty"`

	Marketplaces []string `json:"-"`
}

// Message answers the assistant message to append to the conversation: the
// reply, with its tool calls and reasoning items as received.
func (r *ChatResponse) Message() Message {
	return Message{Role: RoleAssistant, Content: Content{Text: r.Response}, ToolCalls: r.ToolCalls, ReasoningItems: r.ReasoningItems}
}

const finalMarker = "<final>true</final>"

// stripFinal removes the Plexon app's end-of-answer marker from the start of
// a reply.
func stripFinal(s string) string {
	t := strings.TrimLeft(s, " \t\r\n")
	if rest, ok := strings.CutPrefix(t, finalMarker); ok {
		return strings.TrimLeft(rest, " \t\r\n")
	}
	return s
}

// Chat sends one turn and waits for the whole answer.
func (a *Account) Chat(ctx context.Context, req ChatRequest) (*ChatResponse, error) {
	w, err := req.wire(false)
	if err != nil {
		return nil, err
	}
	var out ChatResponse
	h, err := a.call(ctx, request{method: "POST", path: "/api/v1/chat", body: w}, &out)
	if err != nil {
		return nil, err
	}
	out.Response = stripFinal(out.Response)
	out.Marketplaces = marketplaces(h)
	return &out, nil
}

// ChatEventType is the kind of a [ChatEvent].
type ChatEventType string

const (
	// ChatContent carries the next piece of the reply in Text.
	ChatContent ChatEventType = "content"
	// ChatReasoning carries the next piece of the model's reasoning in Text.
	ChatReasoning ChatEventType = "reasoning"
	// ChatToolCall carries a piece of a tool call in ToolCall.
	ChatToolCall ChatEventType = "tool_call"
	// ChatUsage carries the token counts, and Web on a turn that asked for
	// web tools. It can arrive more than once; the last one counts.
	ChatUsage ChatEventType = "usage"
	// ChatMetered carries the charge.
	ChatMetered ChatEventType = "metered"
	// ChatWebTool carries one step on the web in WebTool, as it happens.
	ChatWebTool ChatEventType = "web_tool"
	// ChatSources carries pages found or read in Sources. An address is
	// sent once per turn.
	ChatSources ChatEventType = "sources"
	// ChatCitation carries one citation in Citation. It follows the text it
	// supports.
	ChatCitation ChatEventType = "citation"
)

// ChatEvent is one event of a streamed turn.
type ChatEvent struct {
	Type ChatEventType
	// Text is a piece of the reply or of the reasoning.
	Text string
	// ToolCall is a piece of a tool call: its id and name, and the next
	// piece of its arguments. [ChatStream.Response] holds the whole calls.
	ToolCall *ToolCallPiece
	Usage    *Usage
	// Web rides a usage event of a turn that asked for web tools.
	Web      *WebUsage
	Metered  *Metered
	WebTool  *WebStep
	Sources  []Source
	Citation *Citation
}

// ToolCallPiece is one piece of a streamed tool call.
type ToolCallPiece struct {
	ID   string
	Name string
	Args string
}

// ChatStream is a streamed turn. While it is read it also gathers the whole
// answer, which [ChatStream.Response] returns at any point.
type ChatStream struct {
	*Stream[ChatEvent]
	resp   ChatResponse
	text   strings.Builder
	reason strings.Builder
	// started is false while the first pieces are held back to tell
	// whether the reply opens with the end-of-answer marker. trimLead is
	// set after a marker, until the reply's first visible character.
	started  bool
	trimLead bool
	// seen holds the addresses of the sources gathered so far.
	seen map[string]bool
}

type chatFrame struct {
	Content        string          `json:"content"`
	Reasoning      string          `json:"reasoning"`
	ToolID         string          `json:"tool_id"`
	Name           string          `json:"name"`
	Args           string          `json:"args"`
	Usage          *Usage          `json:"usage"`
	Metered        *Metered        `json:"metered"`
	ReasoningItems json.RawMessage `json:"reasoning_items"`
	ContextWindow  int             `json:"context_window"`
	Web            *WebUsage       `json:"web"`
	WebTool        *WebStep        `json:"web_tool"`
	Sources        []Source        `json:"sources"`
	Citation       *Citation       `json:"citation"`
}

// ChatStream sends one turn and answers its events as they arrive.
//
// An error before the stream opens (no credits, a bad request) is returned
// here. One after it opened is the stream's Err, and the charge of the part
// that was written may have arrived just before it.
func (a *Account) ChatStream(ctx context.Context, req ChatRequest) (*ChatStream, error) {
	w, err := req.wire(true)
	if err != nil {
		return nil, err
	}
	cs := &ChatStream{}
	s, resp, err := openStream(ctx, a, "/api/v1/chat", w, cs.decode)
	if err != nil {
		return nil, err
	}
	cs.Stream = s
	s.atEnd = cs.flush
	cs.resp.Success = true
	cs.resp.Marketplaces = s.marketplaces
	if !isEventStream(resp) {
		// A summarizer turn answers whole even when a stream was asked for.
		defer s.Close()
		b, err := io.ReadAll(io.LimitReader(s.body, maxJSONBody))
		if err != nil {
			return nil, fmt.Errorf("plexon: read chat answer: %w", err)
		}
		var whole ChatResponse
		if err := json.Unmarshal(b, &whole); err != nil {
			return nil, fmt.Errorf("plexon: decode chat answer: %w", err)
		}
		whole.Response = stripFinal(whole.Response)
		whole.Marketplaces = s.marketplaces
		cs.resp = whole
		cs.text.WriteString(whole.Response)
		cs.reason.WriteString(whole.Reasoning)
		cs.started = true
		// The events get their own copies: a caller that edits one must not
		// change the gathered answer.
		if len(whole.Sources) > 0 {
			s.queue = append(s.queue, ChatEvent{Type: ChatSources, Sources: slices.Clone(whole.Sources)})
		}
		if whole.Response != "" {
			s.queue = append(s.queue, ChatEvent{Type: ChatContent, Text: whole.Response})
		}
		for _, c := range whole.Citations {
			s.queue = append(s.queue, ChatEvent{Type: ChatCitation, Citation: &c})
		}
		if whole.Usage != nil {
			s.queue = append(s.queue, ChatEvent{Type: ChatUsage, Usage: whole.Usage, Web: copyWeb(whole.Web)})
		}
		if whole.Metered != nil {
			s.queue = append(s.queue, ChatEvent{Type: ChatMetered, Metered: whole.Metered})
		}
		s.done = true
	}
	return cs, nil
}

// decode turns one event into a ChatEvent and adds it to the gathered answer.
func (cs *ChatStream) decode(typ string, data []byte) (ChatEvent, bool, error) {
	var f chatFrame
	if err := json.Unmarshal(data, &f); err != nil {
		return ChatEvent{}, false, err
	}
	switch ChatEventType(typ) {
	case ChatContent:
		text := f.Content
		if !cs.started {
			// The marker, when a reply carries one, is at its very start.
			// Hold back until enough has arrived to tell.
			held := cs.text.String() + text
			cs.text.Reset()
			trimmed := strings.TrimLeft(held, " \t\r\n")
			if len(trimmed) < len(finalMarker) && strings.HasPrefix(finalMarker, trimmed) {
				cs.text.WriteString(held)
				return ChatEvent{}, false, nil
			}
			cs.started = true
			cs.trimLead = strings.HasPrefix(trimmed, finalMarker)
			text = stripFinal(held)
		}
		if cs.trimLead {
			// The marker may end one piece and the blank line after it
			// open the next.
			if text = strings.TrimLeft(text, " \t\r\n"); text != "" {
				cs.trimLead = false
			}
		}
		if text == "" {
			return ChatEvent{}, false, nil
		}
		cs.text.WriteString(text)
		return ChatEvent{Type: ChatContent, Text: text}, true, nil
	case ChatReasoning:
		text := cmpOr(f.Reasoning, f.Content)
		if text == "" {
			return ChatEvent{}, false, nil
		}
		cs.reason.WriteString(text)
		return ChatEvent{Type: ChatReasoning, Text: text}, true, nil
	case ChatToolCall:
		cs.addToolPiece(f.ToolID, f.Name, f.Args)
		return ChatEvent{Type: ChatToolCall, ToolCall: &ToolCallPiece{ID: f.ToolID, Name: f.Name, Args: f.Args}}, true, nil
	case ChatUsage:
		if f.Usage == nil {
			return ChatEvent{}, false, nil
		}
		cs.resp.Usage = f.Usage
		if f.ContextWindow > 0 {
			cs.resp.ContextWindow = f.ContextWindow
		}
		if f.Web != nil {
			// The first usage event counts only the question: the last
			// one holds the turn's searches and pages.
			cs.resp.Web = f.Web
		}
		return ChatEvent{Type: ChatUsage, Usage: f.Usage, Web: copyWeb(f.Web)}, true, nil
	case ChatWebTool:
		if f.WebTool == nil {
			return ChatEvent{}, false, nil
		}
		return ChatEvent{Type: ChatWebTool, WebTool: f.WebTool}, true, nil
	case ChatSources:
		if len(f.Sources) == 0 {
			return ChatEvent{}, false, nil
		}
		cs.addSources(f.Sources)
		return ChatEvent{Type: ChatSources, Sources: f.Sources}, true, nil
	case ChatCitation:
		if f.Citation == nil {
			return ChatEvent{}, false, nil
		}
		cs.resp.Citations = append(cs.resp.Citations, *f.Citation)
		return ChatEvent{Type: ChatCitation, Citation: f.Citation}, true, nil
	case ChatMetered:
		if f.Metered == nil {
			return ChatEvent{}, false, nil
		}
		cs.resp.Metered = f.Metered
		return ChatEvent{Type: ChatMetered, Metered: f.Metered}, true, nil
	case "reasoning_items":
		cs.resp.ReasoningItems = f.ReasoningItems
	}
	return ChatEvent{}, false, nil
}

// flush runs when the stream ends well. A short reply that looks like the
// start of the marker was held back and is the whole reply: emit it now.
func (cs *ChatStream) flush() (ChatEvent, bool) {
	if cs.started {
		return ChatEvent{}, false
	}
	cs.started = true
	text := stripFinal(cs.text.String())
	cs.text.Reset()
	if text == "" {
		return ChatEvent{}, false
	}
	cs.text.WriteString(text)
	return ChatEvent{Type: ChatContent, Text: text}, true
}

// addSources gathers the sources whose address was not seen yet. The server
// already sends an address once per turn; this keeps the gathered answer
// right if it ever does not. A source with no address is kept as it is.
func (cs *ChatStream) addSources(src []Source) {
	if cs.seen == nil {
		cs.seen = map[string]bool{}
	}
	for _, s := range src {
		if s.URL != "" {
			if cs.seen[s.URL] {
				continue
			}
			cs.seen[s.URL] = true
		}
		cs.resp.Sources = append(cs.resp.Sources, s)
	}
}

func (cs *ChatStream) addToolPiece(id, name, args string) {
	if n := len(cs.resp.ToolCalls); id == "" && n > 0 {
		// Some models send a call's later pieces with no id: they belong
		// to the call that is open.
		cs.resp.ToolCalls[n-1].Function.Arguments += args
		return
	}
	for i := range cs.resp.ToolCalls {
		if cs.resp.ToolCalls[i].ID == id {
			cs.resp.ToolCalls[i].Function.Arguments += args
			if cs.resp.ToolCalls[i].Function.Name == "" {
				cs.resp.ToolCalls[i].Function.Name = name
			}
			return
		}
	}
	cs.resp.ToolCalls = append(cs.resp.ToolCalls, ToolCall{ID: id, Type: "function", Function: FunctionCall{Name: name, Arguments: args}})
}

// Response answers what the stream has gathered so far: the reply, the tool
// calls rebuilt from their pieces, the usage and the charge, and on a turn
// with [WebTools] the sources, the citations and the last usage event's web
// counts. After a stream that failed it holds the part that arrived; see
// [ChatResponse.Web] for what its counts are then. The sources and citations
// are copies, and so are the tool calls and the web counts: editing them does
// not change what the stream gathers.
func (cs *ChatStream) Response() *ChatResponse {
	out := cs.resp
	out.ToolCalls = slices.Clone(cs.resp.ToolCalls)
	out.Sources = slices.Clone(cs.resp.Sources)
	out.Citations = slices.Clone(cs.resp.Citations)
	out.Web = copyWeb(cs.resp.Web)
	out.Response = cs.text.String()
	if !cs.started {
		// Only a prefix of the marker ever arrived: it was the whole reply.
		out.Response = stripFinal(out.Response)
	}
	out.Reasoning = cs.reason.String()
	return &out
}

// Collect reads the stream to its end and answers the whole turn, the same
// as [Account.Chat] would. It closes the stream.
func (cs *ChatStream) Collect() (*ChatResponse, error) {
	defer cs.Close()
	for cs.Next() {
	}
	if err := cs.Err(); err != nil {
		return cs.Response(), err
	}
	return cs.Response(), nil
}
