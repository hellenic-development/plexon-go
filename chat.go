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
	"sync"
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
// Schema. Build one with [JSONSchema].
//
// Delivery says how the schema travels. By default ([DeliveryAuto]) it goes
// as a tool named [AnswerToolName], last in the request's tools, and the
// model is asked to call it with the answer as the call's arguments; where
// that was not measured (see DeliveryAuto) it goes as response_format. The
// caller never sees the answer tool: the call's arguments come back as the
// reply text, and the call is never in [ChatResponse.ToolCalls] or in
// [ChatResponse.Message].
//
// The model behind the call is asked for a document of your schema. Nothing
// guarantees it: the schema is followed on a best effort, and the server
// does not check the answer. The library does. Before sending it compiles
// the schema, and a schema with a keyword the check cannot read is refused
// with [ErrUnsupportedSchema] and nothing is sent (set SkipCheck to send it
// as written). After the answer, [Account.Chat] and [ChatStream.Collect]
// take off a leading <final> marker and one code fence, check the document,
// try the free mends ([ChatResponse.Mends]) on a miss and, when it still
// does not match, hand back the response together with a [*SchemaError]
// that lists the problems. They send a repair call only when
// [ChatRequest.MaxRepairCalls] asks for one; otherwise
// [SchemaError.RepairRequest] builds one for you to send.
//
// The document arrives as the reply text ([ChatResponse.Response],
// [ChatContent] events on a stream). On a stream with the answer tool the
// pieces of the answer call are the content events, and text the model
// writes beside a call is held back to the end of the stream. With
// response_format the library cuts the leading end-of-answer marker from the
// events and from [ChatStream.Response]; the rest comes as the model writes
// it, a fence included. The events are not checked either way.
//
// The server serves a format when the model behind the call can follow one,
// and refuses it with [KeyResponseFormatUnsupported] (400) otherwise, before
// anything is spent, rather than answering without the format. Some models
// follow a format alone and not beside [ChatRequest.Tools]. The server also
// refuses, with [KeyValidationError], a format sent with
// [ChatRequest.WebTools] or on a [ModeSummarizer] call.
//
// Do not copy a format while another goroutine is sending it or checking an
// answer against it with [ChatResponse.CheckFormat]: the compiled schema is
// kept on it.
type ResponseFormat struct {
	// Name names the schema: 1 to 64 ASCII letters, digits, _ or -.
	Name string
	// Schema is a JSON Schema, and must encode to a JSON object. It takes
	// what [Tool.InputSchema] takes: a json.RawMessage, a map, or any value
	// that encodes to one. Its root type may be anything: a schema whose
	// root type is not "object" (a list, say) is wrapped in an object for
	// the answer tool, and the answer is taken out of the wrapper for you.
	Schema any
	// Strict asks the model to follow the schema exactly. [JSONSchema] sets
	// it; set it to false after for a looser match. It is sent only with
	// response_format ([DeliveryFormat]); the answer tool has no such flag.
	Strict bool
	// SkipCheck turns the library's check off for this format: the schema is
	// sent as written, even with keywords the check cannot read, and the
	// answer is not checked, mended or repaired. [ChatResponse.Response]
	// still has the marker and a code fence taken off. The delivery is the
	// same as without it.
	SkipCheck bool
	// Delivery is how the schema travels to the model: [DeliveryAuto] (the
	// zero value), [DeliveryTool] or [DeliveryFormat].
	Delivery Delivery

	// compiled is the schema compiled from the bytes it was built from,
	// read and written under formatMu. A plain pointer, not a lock or a
	// sync.Once, so a ResponseFormat stays a value that can be copied.
	compiled *compiledFormat
}

// compiledFormat is a compiled schema beside the encoded bytes it was built
// from. It is never changed once made.
type compiledFormat struct {
	raw    []byte
	schema *schema
}

// formatMu guards the compiled field of every ResponseFormat. It is held
// only to read or swap the pointer, never while compiling.
var formatMu sync.Mutex

// JSONSchema answers a strict [ResponseFormat] for name and schema. For a
// non-strict one, set Strict to false on the result.
func JSONSchema(name string, schema any) *ResponseFormat {
	return &ResponseFormat{Name: name, Schema: schema, Strict: true}
}

// ErrInvalidResponseFormat is returned, before any request is sent, for a
// [ResponseFormat] whose name or schema the server would refuse, or whose
// schema the library cannot check (that one is also [ErrUnsupportedSchema]).
// A schema Go cannot encode answers "schema does not encode"; that includes a
// Go value (a map, a struct) nested past the encoder's own limit of 10000,
// which only this library has. A json.RawMessage that deep answers the
// shared depth text instead when the schema is checked; with SkipCheck set
// it cannot be sent either and answers "schema does not encode".
var ErrInvalidResponseFormat = errors.New("plexon: invalid response format")

type responseFormatWire struct {
	Type       string `json:"type"`
	JSONSchema struct {
		Name   string          `json:"name"`
		Schema json.RawMessage `json:"schema"`
		Strict bool            `json:"strict"`
	} `json:"json_schema"`
}

// prepare checks f the way the server does and answers the schema's encoded
// bytes, the ones either delivery sends, and, unless SkipCheck is set, the
// compiled schema the answer is checked against. The schema is encoded here
// once, so a value that cannot be encoded is refused before the request
// instead of failing inside it.
func (f *ResponseFormat) prepare() ([]byte, *schema, error) {
	if !validSchemaName(f.Name) {
		return nil, nil, fmt.Errorf("%w: name \"%s\" is not 1 to 64 ASCII letters, digits, _ or -", ErrInvalidResponseFormat, f.Name)
	}
	b, err := f.encode(!f.SkipCheck)
	if err != nil {
		return nil, nil, err
	}
	var s *schema
	if !f.SkipCheck {
		if s, err = f.compile(b); err != nil {
			return nil, nil, invalidFormat(err)
		}
	}
	return b, s, nil
}

// formatWire answers the response_format of the format delivery for the
// schema bytes b.
func (f *ResponseFormat) formatWire(b []byte) *responseFormatWire {
	w := &responseFormatWire{Type: "json_schema"}
	w.JSONSchema.Name, w.JSONSchema.Schema, w.JSONSchema.Strict = f.Name, b, f.Strict
	return w
}

// encode answers the schema's JSON bytes, which must be an object. With
// check set the bytes are about to be compiled, so a schema text too deep for
// Go's own encoder still gets the check's depth refusal (see marshalSchema).
func (f *ResponseFormat) encode(check bool) ([]byte, error) {
	var b []byte
	var err error
	if check {
		b, err = marshalSchema(f.Schema)
	} else {
		b, err = json.Marshal(f.Schema)
	}
	if err != nil {
		return nil, fmt.Errorf("%w: schema does not encode: %v", ErrInvalidResponseFormat, err)
	}
	if len(b) == 0 || b[0] != '{' {
		return nil, fmt.Errorf("%w: schema is not a JSON object", ErrInvalidResponseFormat)
	}
	return b, nil
}

// marshalSchema answers a schema's JSON bytes for the check. Go's encoder
// stops at its own depth (10000), before the check's scan could answer the
// shared text "schema is nested deeper than 512 levels". A schema handed over
// as text (json.RawMessage) that the scan finds too deep is therefore
// answered as written, and the compile refuses it with that text. A Go value
// nested past the encoder's limit has no text to scan and still answers
// "schema does not encode" (a difference of this library only).
func marshalSchema(v any) ([]byte, error) {
	b, err := json.Marshal(v)
	if raw, ok := v.(json.RawMessage); ok && err != nil && tooDeep([]byte(raw), maxSchemaDepth) {
		return bytes.TrimLeft(raw, " \t\r\n"), nil
	}
	return b, err
}

// invalidFormat words a refusal of the check for a format that is about to
// be sent with the check on.
func invalidFormat(refusal error) error {
	return fmt.Errorf("%w: %w; set SkipCheck to send the schema as written", ErrInvalidResponseFormat, refusal)
}

// compile answers the schema compiled from b, the bytes encode answered. The
// last compiled schema is kept on f and used again while the bytes are the
// same, so a Schema changed after a call is compiled again. A refusal is
// answered as the bare *schemaRefusal and never kept: each caller words it
// for its own path.
func (f *ResponseFormat) compile(b []byte) (*schema, error) {
	formatMu.Lock()
	c := f.compiled
	formatMu.Unlock()
	if c != nil && bytes.Equal(c.raw, b) {
		return c.schema, nil
	}
	s, err := compileSchema(b)
	if err != nil {
		return nil, err
	}
	formatMu.Lock()
	f.compiled = &compiledFormat{raw: b, schema: s}
	formatMu.Unlock()
	return s, nil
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
	// MaxRepairCalls is how many repair calls [Account.Chat] and
	// [ChatStream.Collect] may send after an answer that does not match its
	// ResponseFormat, 0 to 3. Zero, the default, sends none: the call
	// reaches the server once. Each repair call is charged like the first,
	// and is the request [SchemaError.RepairRequest] builds, in the form it
	// picks for the answer that missed.
	MaxRepairCalls int

	// WebTools lets the model look things up on the web for this turn. Nil,
	// or all false, asks for nothing. See [WebTools] for what each costs.
	WebTools *WebTools

	// Knowledge searches your company's knowledge stores for the question
	// and hands the passages to the model with it, for 0.1 credit once per
	// question. Nil asks for nothing; a non-nil empty value searches every
	// store of your company. See [KnowledgeAsk]. A repair request
	// ([SchemaError.RepairRequest]) carries no Knowledge; set it again, with
	// Query, if the repair needs the passages; that call pays the fee again.
	Knowledge *KnowledgeAsk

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
	// Knowledge follows web_tools: the C# library sends the same order.
	Knowledge *KnowledgeAsk `json:"knowledge,omitempty"`
	// ResponseFormat stays the last key: the C# library sends the same body.
	// The tool delivery leaves it out.
	ResponseFormat *responseFormatWire `json:"response_format,omitempty"`

	// answer is what the read of the reply needs to know about the format
	// that was sent, nil when the request has none. Never sent.
	answer *answerSpec
}

// maxRepairCalls is the most repair calls a request may ask for.
const maxRepairCalls = 3

// wire checks r and answers the body to send. The tests before sending run
// in the contract's order: the messages, MaxRepairCalls, the format's own
// tests, then the delivery and its refusals (see answerWire).
func (r ChatRequest) wire(stream bool) (chatWire, error) {
	var w chatWire
	if len(r.Messages) == 0 {
		return w, errors.New("plexon: a chat request needs at least one message")
	}
	if r.MaxRepairCalls < 0 || r.MaxRepairCalls > maxRepairCalls {
		return w, fmt.Errorf("plexon: MaxRepairCalls must be 0 to %d, got %d", maxRepairCalls, r.MaxRepairCalls)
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
	w.Knowledge = r.Knowledge
	if r.ResponseFormat != nil {
		if err := r.answerWire(&w); err != nil {
			return w, err
		}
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
	// On a call with a [ResponseFormat] it is the JSON document as the
	// library read it: white space trimmed, the marker cut and one code
	// fence around the whole text taken off, the mends of Mends applied.
	// With the answer tool it is the answer call's arguments read that way
	// (the reply's own text is dropped), unless the reply called a tool of
	// yours: it is then the reply's text, and ToolCalls holds your calls.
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
	// FormatHeld is the server's word that the model that answered holds an
	// answer to a schema while it writes it, when the schema is sent as
	// response_format with no tools. It is not a promise: an answer cut short
	// by the output limit still misses. The library reads it to choose the
	// form of a repair call ([SchemaError.RepairRequest]). On a stream it
	// arrives with the usage event that carries ContextWindow.
	FormatHeld bool `json:"format_held,omitempty"`

	// Sources are the pages a turn with [WebTools] found or read, each
	// address once, in the order they were first seen.
	Sources []Source `json:"sources,omitempty"`
	// Citations tie parts of the reply to their pages, in reply order.
	Citations []Citation `json:"citations,omitempty"`
	// Web is nil on a turn that did not ask for web tools. After a stream
	// that was cut it holds the counts of the last usage event that arrived,
	// which for a turn cut early are the first event's zeros.
	Web *WebUsage `json:"web,omitempty"`

	// Knowledge is what a call with [ChatRequest.Knowledge] found and handed
	// to the model. It is nil on a call that did not ask.
	Knowledge *KnowledgeUsage `json:"knowledge,omitempty"`

	Marketplaces []string `json:"-"`

	// Mends are the mends the library made to the answer's document before
	// it matched its schema, in the order they ran. Empty on every other
	// response.
	Mends []Mend `json:"-"`
	// Repairs are the earlier answers of a call that sent repair calls
	// ([ChatRequest.MaxRepairCalls]), oldest first, each with its own usage,
	// charge and problems. This response is the last answer served. Empty
	// when no repair call was served.
	Repairs []RepairAttempt `json:"-"`

	// answerCall is the call to the answer tool this response was read from,
	// as received, nil when the answer was not an answer call. It never
	// enters ToolCalls or Message: only a repair request carries it back.
	answerCall *ToolCall
	// unwrapped is set when the answer was taken out of the wrapper the
	// request sent around a schema whose top level is not an object.
	unwrapped bool

	// read marks a Response that Chat or Collect already read as a document
	// (marker cut, one fence taken off). Document, Decode and CheckFormat
	// use such a Response as it is: reading it a second time would cut a
	// second marker, or one written inside the fence.
	read bool
}

// document answers the JSON document of r: Response as it is when the
// library already read it, otherwise Response read by readDocument.
func (r *ChatResponse) document() string {
	if r.read {
		return r.Response
	}
	return readDocument(r.Response)
}

// Message answers the assistant message to append to the conversation: the
// reply, with its tool calls and reasoning items as received. An answer that
// came through the answer tool is a text message holding the document: the
// answer call never enters a history, so no call is left without a result.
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

// Chat sends one turn and waits for the whole answer. With a
// [ChatRequest.ResponseFormat] whose answer does not match its schema, Chat
// returns a non-nil response together with a [*SchemaError]. That is unusual
// in Go, and deliberate: the call was served and charged, so the answer, its
// usage and its charge are still yours.
//
// With a format, Response is the document as the library read it (marker and
// one code fence taken off, also with SkipCheck), and unless SkipCheck is
// set it is checked against the schema and mended on a miss. With the answer
// tool, an answer that calls one of your tools is not checked. With
// response_format ([DeliveryFormat]) only a call with no text beside it is
// left unchecked: text beside a call is checked like any answer. Without a
// format nothing is read or checked.
//
// Chat sends one request unless [ChatRequest.MaxRepairCalls] asks for
// repair calls: after a miss it then sends up to that many, each built as
// [SchemaError.RepairRequest] builds it and charged like the first. A miss
// on an answer that called one of your tools is never repaired: the
// [*SchemaError] comes back beside the response, its ToolCalls intact. The
// response returned is the last one served, with the earlier ones in its
// Repairs. A repair call that fails ends the repairs with a [*RepairError]
// beside that response.
func (a *Account) Chat(ctx context.Context, req ChatRequest) (*ChatResponse, error) {
	w, err := req.wire(false)
	if err != nil {
		return nil, err
	}
	resp, err := a.chatOnce(ctx, w)
	if resp == nil {
		return nil, err
	}
	return a.repair(ctx, req, resp, err)
}

// chatOnce sends one body and reads the reply by the request's format. A
// call that failed answers a nil response; a reply that misses its schema
// answers the response and a *SchemaError.
func (a *Account) chatOnce(ctx context.Context, w chatWire) (*ChatResponse, error) {
	var out ChatResponse
	h, err := a.call(ctx, request{method: "POST", path: "/api/v1/chat", body: w}, &out)
	if err != nil {
		return nil, err
	}
	out.Marketplaces = marketplaces(h)
	return &out, w.answer.read(&out)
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
	// ChatKnowledge carries, in Knowledge, what a turn with
	// [ChatRequest.Knowledge] found. It arrives once, before the first piece
	// of the reply.
	ChatKnowledge ChatEventType = "knowledge"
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
	// Knowledge rides a knowledge event. It is the event's own copy.
	Knowledge *KnowledgeUsage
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

	// answer is what the request's response format asks of the read, nil
	// when it had none. raw gathers the reply's text exactly as it arrived,
	// marker included, only when a format was sent: Collect reads the
	// document from it, so one marker is cut and never two. With the tool
	// delivery raw is also the content held back from the events.
	answer *answerSpec
	raw    strings.Builder

	// The tool delivery only: the first answer call with its arguments
	// gathered so far (never in resp.ToolCalls), the ids of later answer
	// calls, the call a piece with no id joins, and whether a tool of the
	// caller's was called.
	ansCall      *ToolCall
	laterAnswers []string
	open         openCall
	callerCalled bool

	// acct and req send the repair calls of Collect. req holds its own copy
	// of the caller's Messages when repairs were asked for.
	acct *Account
	req  ChatRequest

	// collected is set by the first Collect, which keeps its verdict in
	// collectedResp and collectedErr: every later Collect answers those and
	// sends nothing, since a repair call is charged.
	collected     bool
	collectedResp *ChatResponse
	collectedErr  error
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
	FormatHeld     bool            `json:"format_held"`
	Web            *WebUsage       `json:"web"`
	WebTool        *WebStep        `json:"web_tool"`
	Sources        []Source        `json:"sources"`
	Citation       *Citation       `json:"citation"`
	Knowledge      *KnowledgeUsage `json:"knowledge"`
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
	if req.MaxRepairCalls > 0 {
		// The repair is built from these messages when Collect runs, later:
		// a caller who changes its slice before then must not change it.
		req.Messages = slices.Clone(req.Messages)
	}
	cs := &ChatStream{answer: w.answer, acct: a, req: req}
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
		var text string
		switch {
		case cs.toolDelivery():
			text = cs.wholeTool(&whole)
		case cs.answer != nil:
			cs.raw.WriteString(whole.Response)
			fallthrough
		default:
			text = stripFinal(whole.Response)
			cs.text.WriteString(text)
		}
		whole.Response = text
		whole.Marketplaces = s.marketplaces
		cs.resp = whole
		cs.reason.WriteString(whole.Reasoning)
		cs.started = true
		// The events get their own copies: a caller that edits one must not
		// change the gathered answer.
		if whole.Knowledge != nil {
			s.queue = append(s.queue, ChatEvent{Type: ChatKnowledge, Knowledge: copyKnowledge(whole.Knowledge)})
		}
		if len(whole.Sources) > 0 {
			s.queue = append(s.queue, ChatEvent{Type: ChatSources, Sources: slices.Clone(whole.Sources)})
		}
		if text != "" {
			s.queue = append(s.queue, ChatEvent{Type: ChatContent, Text: text})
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
		s.done, s.complete = true, true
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
		if cs.answer != nil {
			cs.raw.WriteString(text)
		}
		if cs.toolDelivery() {
			// Held back to the end: see flushTool.
			return ChatEvent{}, false, nil
		}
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
		if cs.toolDelivery() {
			ev, ok := cs.decodeToolPiece(f.ToolID, f.Name, f.Args)
			return ev, ok, nil
		}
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
		if f.FormatHeld {
			cs.resp.FormatHeld = true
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
	case ChatKnowledge:
		// Sent once per call; a later frame would not replace the usage the
		// model was handed.
		if f.Knowledge == nil || cs.resp.Knowledge != nil {
			return ChatEvent{}, false, nil
		}
		cs.resp.Knowledge = f.Knowledge
		return ChatEvent{Type: ChatKnowledge, Knowledge: copyKnowledge(f.Knowledge)}, true, nil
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
// With the tool delivery, flushTool decides.
func (cs *ChatStream) flush() (ChatEvent, bool) {
	if cs.toolDelivery() {
		return cs.flushTool()
	}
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
// are copies, and so are the tool calls, the web counts and the knowledge
// usage: editing them does not change what the stream gathers.
//
// The reply is the text as it arrived, with only the end-of-answer marker
// cut, even on a turn with a [ResponseFormat]: Response does not take off a
// code fence and does not check the document. With the answer tool it is the
// answer call's arguments gathered so far when that call is the only one,
// still inside the wrapper when the request sent one, and the held text
// otherwise; the answer call is never in its ToolCalls. [ChatStream.Collect]
// reads and checks once the whole answer arrived, and its verdict is the one
// to trust: [ChatResponse.CheckFormat] on what Response returns reads this
// text again, after the marker was already cut.
func (cs *ChatStream) Response() *ChatResponse {
	out := cs.resp
	out.ToolCalls = slices.Clone(cs.resp.ToolCalls)
	out.Sources = slices.Clone(cs.resp.Sources)
	out.Citations = slices.Clone(cs.resp.Citations)
	out.Web = copyWeb(cs.resp.Web)
	out.Knowledge = copyKnowledge(cs.resp.Knowledge)
	switch {
	case cs.toolDelivery():
		out.Response = cs.toolResponseText()
	case !cs.started:
		// Only a prefix of the marker ever arrived: it was the whole reply.
		out.Response = stripFinal(cs.text.String())
	default:
		out.Response = cs.text.String()
	}
	out.Reasoning = cs.reason.String()
	return &out
}

// Collect reads the stream to its end and answers the whole turn, the same
// as [Account.Chat] would. It closes the stream.
//
// On a turn with a [ResponseFormat] that ended well, Collect reads the
// gathered reply exactly as [Account.Chat] reads a whole one (marker and one
// code fence taken off, the answer call's arguments as the answer) and,
// unless SkipCheck is set, checks and mends it. A mismatch returns the
// response together with a [*SchemaError], as Chat does, and the repair
// calls [ChatRequest.MaxRepairCalls] asks for are sent as plain calls, not
// streams. After a stream that failed it returns what arrived and the
// stream's error, unchecked and never repaired.
//
// The document is read and checked only when the whole answer arrived: the
// stream's closing marker was read, or the answer came as one body. A loop
// left early is not enough to stop that, since Collect reads on to the end.
// After you called Close before the end, though, Collect answers what
// [ChatStream.Response] answers, neither read nor checked, and no error.
//
// The first Collect is the verdict. A later Collect answers the same
// response and the same error again and sends nothing: no repair call is
// sent twice.
func (cs *ChatStream) Collect() (*ChatResponse, error) {
	if !cs.collected {
		cs.collectedResp, cs.collectedErr = cs.collect()
		cs.collected = true
	}
	return cs.collectedResp, cs.collectedErr
}

// collect is the first Collect.
func (cs *ChatStream) collect() (*ChatResponse, error) {
	defer cs.Close()
	for cs.Next() {
	}
	resp := cs.Response()
	if err := cs.Err(); err != nil {
		return resp, err
	}
	if cs.answer == nil || !cs.complete {
		// No format, or a stream closed before its end: the part that
		// arrived, as it is.
		return resp, nil
	}
	cs.gathered(resp)
	err := cs.answer.read(resp)
	return cs.acct.repair(cs.ctx, cs.req, resp, err)
}

// ErrSchemaMismatch matches a [*SchemaError] with errors.Is: the answer was
// served and charged, and its JSON document does not match the schema.
var ErrSchemaMismatch = errors.New("plexon: the JSON document does not match its schema")

// SchemaError is a JSON document that does not match its schema. From a chat
// call it comes back beside the response, which it also holds: the call was
// served and charged, so the answer is yours to log, show or repair.
type SchemaError struct {
	// Response is the answer that was served and charged, the last one when
	// repair calls were sent (its Repairs holds the earlier ones). It is nil
	// from [ToolCall.CheckArguments].
	Response *ChatResponse
	// Problems are the places that do not match, 1 to 10 of them. The check
	// stops counting at 10.
	Problems []SchemaProblem
}

// Error answers the problems, joined by "; ".
func (e *SchemaError) Error() string {
	parts := make([]string, len(e.Problems))
	for i, p := range e.Problems {
		parts[i] = p.String()
	}
	return ErrSchemaMismatch.Error() + ": " + strings.Join(parts, "; ")
}

// Is lets errors.Is match [ErrSchemaMismatch].
func (e *SchemaError) Is(target error) bool { return target == ErrSchemaMismatch }

// CheckArguments checks the call's arguments against tool's InputSchema.
// Empty arguments are read as {}, as [ToolCall.DecodeArguments] reads them;
// no marker or code fence is taken off. A mismatch is a [*SchemaError] with
// a nil Response. A schema the check cannot read, or one that is not a JSON
// object, answers an error that matches [ErrUnsupportedSchema].
//
// Nothing calls it for you, and a tool whose schema it cannot read is still
// sent with a chat call.
func (t ToolCall) CheckArguments(tool Tool) error {
	b, err := marshalSchema(tool.InputSchema)
	if err != nil || len(b) == 0 || b[0] != '{' {
		return fmt.Errorf("plexon: tool \"%s\": %w", tool.Name, refuseNotSchema(""))
	}
	s, err := compileSchema(b)
	if err != nil {
		return fmt.Errorf("plexon: tool \"%s\": %w", tool.Name, err)
	}
	args := trimASCIISpace(t.Function.Arguments)
	if args == "" {
		args = "{}"
	}
	if problems := s.check(args); len(problems) > 0 {
		return &SchemaError{Problems: problems}
	}
	return nil
}

// CheckFormat checks the answer's JSON document against f's schema, even
// when f has SkipCheck set: calling it is asking for the check. It answers
// nil for a nil f, and for an answer that calls a tool and has no text. A
// mismatch is a [*SchemaError] whose Response is r.
//
// A schema the check cannot read answers an error that matches
// [ErrUnsupportedSchema]. Without SkipCheck it is the error the format gets
// before sending, which also matches [ErrInvalidResponseFormat] and says to
// set SkipCheck. With SkipCheck set the format is fine to send, so the error
// reads "plexon: the schema cannot be checked: " and the reason, and does
// not match [ErrInvalidResponseFormat]. A schema that does not encode, or is
// not a JSON object, answers the format's own error either way.
//
// The document is read the way [ChatResponse.Document] reads it. r is not
// changed.
func (r *ChatResponse) CheckFormat(f *ResponseFormat) error {
	if f == nil || r.toolCallOnly() {
		return nil
	}
	b, err := f.encode(true)
	if err != nil {
		return err
	}
	s, err := f.compile(b)
	if err != nil {
		if f.SkipCheck {
			return fmt.Errorf("%w: %w", ErrUnsupportedSchema, err)
		}
		return invalidFormat(err)
	}
	return r.checkAgainst(s)
}

// toolCallOnly reports an answer that calls a tool and writes no text: it
// has no document to check.
func (r *ChatResponse) toolCallOnly() bool {
	return len(r.ToolCalls) > 0 && trimASCIISpace(r.Response) == ""
}

// checkAgainst checks the document of r against s.
func (r *ChatResponse) checkAgainst(s *schema) error {
	if r.toolCallOnly() {
		return nil
	}
	if problems := s.check(r.document()); len(problems) > 0 {
		return &SchemaError{Response: r, Problems: problems}
	}
	return nil
}

// Document answers the JSON document of the answer. It does not parse it.
//
// On a response that [Account.Chat] or [ChatStream.Collect] answered for a
// call with a [ResponseFormat], the document is Response as it is: the
// library read it once already and does not read it again. On any other
// response (a call with no format, [ChatStream.Response], one you built) it
// is Response with white space trimmed, a leading <final> marker cut and one
// Markdown code fence around the whole text taken off.
func (r *ChatResponse) Document() []byte { return []byte(r.document()) }

// Decode reads the answer's JSON document ([ChatResponse.Document]) into v
// with json.Unmarshal.
func (r *ChatResponse) Decode(v any) error { return json.Unmarshal(r.Document(), v) }
