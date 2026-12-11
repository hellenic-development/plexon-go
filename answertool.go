package plexon

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
)

// Delivery is how a [ResponseFormat]'s schema travels to the model.
type Delivery string

const (
	// DeliveryAuto is the zero value: the answer tool where it was measured
	// to work, the format everywhere else. That is the tool on [ModelDefault]
	// and [ModelCode] in [ModeAsk], on a call that asks for no web tools,
	// with a schema that can travel as a tool; the format on any other model
	// name, on a summarizer call, beside web tools (the server refuses tools
	// beside them), and for a schema whose top level is not an object and
	// that holds a $ref.
	DeliveryAuto Delivery = ""
	// DeliveryTool sends the schema as the answer tool ([AnswerToolName]),
	// last in the request's tools, and asks the model to call it. A schema
	// whose top level is not an object travels inside a wrapper object with
	// one member, "answer"; one that also holds a $ref cannot, and is
	// refused before sending.
	DeliveryTool Delivery = "tool"
	// DeliveryFormat sends the schema as response_format, Strict included.
	// A conversation that sends calls with and without a format can set it:
	// the answer tool changes the tools array, so such calls share no cached
	// prefix.
	DeliveryFormat Delivery = "format"
)

// AnswerToolName is the name of the answer tool the tool delivery adds to a
// request. A tool of yours with this name is refused on a call whose
// delivery comes out as the tool.
const AnswerToolName = "submit_answer"

const answerToolDescription = "Submits your final answer. Call it once, with the whole answer as its arguments."

// answerToolInstruction rides in the request's instructions whenever the
// answer tool is sent, after the caller's own and a blank line. The backing
// model does not always honor a forced tool choice while it is thinking, and
// then answers in prose: replaying recorded requests on 2026-12-11, 33 of 196
// forced calls came back as text without this sentence and 0 of 216 with it.
// It is constant text, so a caller's cached prefix stays stable.
const answerToolInstruction = "Hand in your final answer by calling the submit_answer tool, with the whole answer as its arguments. Never write the final answer as text."

// answerSpec is what the read of a reply needs to know about the format a
// request sent: the format, whether it went out as the answer tool, whether
// the schema went inside the wrapper, and the compiled schema (nil with
// SkipCheck).
type answerSpec struct {
	format  *ResponseFormat
	tool    bool
	wrapped bool
	check   *schema
}

// answerWire puts r's ResponseFormat on w by its delivery. The refusals run
// in the contract's order: the format's own tests (name, encode, object,
// compile), the delivery value, a schema that cannot travel as a tool, then
// a caller's tool with the answer tool's name.
func (r ChatRequest) answerWire(w *chatWire) error {
	f := r.ResponseFormat
	b, s, err := f.prepare()
	if err != nil {
		return err
	}
	spec := &answerSpec{format: f, check: s}
	switch f.Delivery {
	case DeliveryAuto, DeliveryTool, DeliveryFormat:
	default:
		return fmt.Errorf("%w: delivery \"%s\" is not auto, tool or format", ErrInvalidResponseFormat, f.Delivery)
	}
	var refused bool
	spec.tool, spec.wrapped, refused = r.answerDelivery(b)
	if refused {
		return fmt.Errorf("%w: a schema whose top level is not an object and that holds a $ref cannot travel as the answer tool; use the format delivery", ErrInvalidResponseFormat)
	}
	w.answer = spec
	if !spec.tool {
		w.ResponseFormat = f.formatWire(b)
		return nil
	}
	if slices.ContainsFunc(r.Tools, func(t Tool) bool { return t.Name == AnswerToolName }) {
		return fmt.Errorf("%w: a tool is named \"%s\", the name of the answer tool; rename it or use the format delivery", ErrInvalidResponseFormat, AnswerToolName)
	}
	if spec.wrapped {
		b = wrapSchema(b)
	}
	// A new slice: the caller's Tools may have room to spare, and an append
	// in place would write the answer tool into it.
	tools := make([]Tool, 0, len(r.Tools)+1)
	tools = append(tools, r.Tools...)
	w.MCPTools = append(tools, Tool{Name: AnswerToolName, Description: answerToolDescription, InputSchema: json.RawMessage(b)})
	w.ToolChoice = answerToolChoice(len(r.Tools) > 0, r.ToolChoice)
	w.CustomSystemPrompts = answerToolInstruction
	if r.Instructions != "" {
		w.CustomSystemPrompts = r.Instructions + "\n\n" + answerToolInstruction
	}
	return nil
}

// answerDelivery answers how r's ResponseFormat, whose schema encodes to b,
// travels (contract 3.1): tool reports the answer tool, wrapped a schema
// whose root type is not "object" (reported under any delivery but the
// format), and refused a DeliveryTool schema that cannot travel as a tool.
// answerWire and the held form of a repair both ask it, so the two never
// disagree on which delivery a call got. A Delivery value that is not one of
// the three is the format here; answerWire refuses it first.
func (r ChatRequest) answerDelivery(b []byte) (tool, wrapped, refused bool) {
	d := r.ResponseFormat.Delivery
	if d != DeliveryAuto && d != DeliveryTool {
		return false, false, false
	}
	wrapped = !rootTypeIsObject(b)
	travels := !wrapped || !holdsRef(b)
	if d == DeliveryTool {
		return travels, wrapped, !travels
	}
	return travels && r.autoPicksTheTool(), wrapped, false
}

// autoPicksTheTool reports the calls [DeliveryAuto] sends as the tool, the
// schema aside: the two models measured with it, a question (not a
// summarizer call), and no web tools, which the server refuses beside tools.
func (r ChatRequest) autoPicksTheTool() bool {
	switch cmpOr(r.Model, ModelDefault) {
	case ModelDefault, ModelCode:
	default:
		return false
	}
	return cmpOr(r.Mode, ModeAsk) == ModeAsk && !r.WebTools.asks()
}

// answerToolChoice answers the tool_choice sent beside the answer tool. With
// no tools of the caller's only the answer can be called. Beside them, a free
// choice becomes "required" so the model calls a tool or answers through the
// answer tool, and "none" (the last pass of a loop) leaves only the answer.
// A tool's name is that call.
func answerToolChoice(callerTools bool, choice string) string {
	if !callerTools {
		return AnswerToolName
	}
	switch choice {
	case "", ToolChoiceAuto, ToolChoiceRequired:
		return ToolChoiceRequired
	case ToolChoiceNone:
		return AnswerToolName
	}
	return choice
}

// rootTypeIsObject reports a schema whose root member "type" is exactly the
// string "object". Anything else (no type, a list of types, another name)
// travels inside the wrapper.
func rootTypeIsObject(b []byte) bool {
	var root map[string]json.RawMessage
	if json.Unmarshal(b, &root) != nil {
		return false
	}
	var t string
	return json.Unmarshal(root["type"], &t) == nil && t == "object"
}

// holdsRef reports a schema where some object, at any depth, has a member
// named "$ref". It is lexical on purpose (the C# library reads it the same
// way): a pointer such as #/$defs/row would point elsewhere once the schema
// sits under the wrapper's "answer".
func holdsRef(b []byte) bool {
	var v any
	if json.Unmarshal(b, &v) != nil {
		return false
	}
	var walk func(v any) bool
	walk = func(v any) bool {
		switch v := v.(type) {
		case map[string]any:
			if _, ok := v["$ref"]; ok {
				return true
			}
			for _, m := range v {
				if walk(m) {
					return true
				}
			}
		case []any:
			return slices.ContainsFunc(v, walk)
		}
		return false
	}
	return walk(v)
}

// read reads the reply r in place: the one read Chat and Collect share. r
// holds the reply as received (its text with any marker, every tool call).
// With no format (a nil spec) only the end-of-answer marker is cut.
//
// With the tool delivery a reply that calls one of the caller's tools is
// returned as those calls and its text, answer calls dropped, and is never
// checked: inside a tool loop that is the next step, not an answer. A reply
// with answer calls and no other is the first one's arguments, the rest
// dropped; a reply with no call at all is its text. Either is then read like
// a text answer (marker, one fence), checked and mended unless SkipCheck.
// Wrapped arguments that are not JSON first try unwrapEdges. A miss answers
// a *SchemaError whose Response is r.
func (a *answerSpec) read(r *ChatResponse) error {
	if a == nil {
		r.Response = stripFinal(r.Response)
		return nil
	}
	// rescue marks wrapped arguments that are not JSON: the edges mend may
	// still find the wrapper in them (see unwrapEdges).
	rescue := false
	if a.tool {
		var answers, others []ToolCall
		for _, c := range r.ToolCalls {
			if c.Function.Name == AnswerToolName {
				answers = append(answers, c)
			} else {
				others = append(others, c)
			}
		}
		if len(others) > 0 {
			r.ToolCalls, r.Response = others, stripFinal(r.Response)
			return nil
		}
		r.ToolCalls = nil
		if len(answers) > 0 {
			call := answers[0]
			r.answerCall = &call
			r.Response, r.unwrapped = a.answerText(call.Function.Arguments)
			rescue = a.wrapped && !r.unwrapped && !json.Valid([]byte(r.Response))
		} else {
			r.Response = readDocument(r.Response)
		}
	} else {
		r.Response = readDocument(r.Response)
	}
	r.read = true
	if a.check == nil || r.toolCallOnly() {
		return nil
	}
	if rescue {
		doc, mends, found, ok := a.unwrapEdges(r.Response)
		if ok {
			r.Response, r.Mends, r.unwrapped = doc, mends, true
			return nil
		}
		if found {
			// The wrapper was there and its answer misses: the mends must not
			// run on the arguments as a whole, or a schema that allows an
			// object could accept the wrapper itself.
			return &SchemaError{Response: r, Problems: a.check.check(r.Response)}
		}
	}
	doc, mends, problems := a.check.checkMended(r.Response)
	if len(problems) > 0 {
		return &SchemaError{Response: r, Problems: problems}
	}
	r.Response, r.Mends = doc, mends
	return nil
}

// answerText answers the document of an answer call's arguments: read like a
// text answer, then, when the request sent the wrapper, the value of its
// "answer" member exactly as the model wrote it. Arguments with no such
// member are the document as they are. unwrapped reports which.
func (a *answerSpec) answerText(args string) (doc string, unwrapped bool) {
	doc = readDocument(args)
	if !a.wrapped {
		return doc, false
	}
	var obj map[string]json.RawMessage
	if json.Unmarshal([]byte(doc), &obj) == nil {
		if v, ok := obj["answer"]; ok {
			return trimASCIISpace(string(v)), true
		}
	}
	return doc, false
}

// unwrapEdges rescues wrapped arguments that are not JSON, args as read
// like a text answer. The edges mend runs on the arguments themselves; when
// its result is an object with an "answer" member, that member's value as
// written is the candidate, and it goes through the check and the mends
// like any answer. found reports that the member was there; ok reports a
// candidate that matched, and mends are then the edges mend and whatever the
// candidate needed after it.
//
// Running the mends on the arguments as a whole would be wrong: the edges
// mend could hand back the wrapper itself, which a schema with no root type
// accepts, and a cut-short wrapper would be checked as the wrapper and
// miss. When the member is there and its value does not match, the caller
// reports the miss of the arguments and mends nothing more; with no such
// member the arguments go to the usual path.
func (a *answerSpec) unwrapEdges(args string) (doc string, mends []Mend, found, ok bool) {
	e, mended := mendEdges(args)
	if !mended {
		return "", nil, false, false
	}
	var obj map[string]json.RawMessage
	if json.Unmarshal([]byte(e), &obj) != nil {
		return "", nil, false, false
	}
	v, found := obj["answer"]
	if !found {
		return "", nil, false, false
	}
	doc, more, problems := a.check.checkMended(trimASCIISpace(string(v)))
	if len(problems) > 0 {
		return "", nil, true, false
	}
	return doc, append([]Mend{{MendEdges, 1}}, more...), true, true
}

// openCall is the call a streamed tool_call piece with no id joins.
type openCall int

const (
	openNone openCall = iota
	openCaller
	openAnswer      // the first answer call
	openLaterAnswer // an answer call after the first, discarded
)

// toolDelivery reports a stream whose request sent the answer tool.
func (cs *ChatStream) toolDelivery() bool { return cs.answer != nil && cs.answer.tool }

// decodeToolPiece routes one tool_call piece of a stream sent with the answer
// tool. A piece is the answer call's when it is named submit_answer, or has
// no id while an answer call is open. The first answer call is gathered
// apart and its pieces are the stream's text, unless the request sent the
// wrapper (the pieces would be the wrapper's) or a tool of the caller's was
// already called (the reply is that call, and the answer will be dropped).
// Later answer calls are discarded. Every other piece is the caller's.
func (cs *ChatStream) decodeToolPiece(id, name, args string) (ChatEvent, bool) {
	which := openCaller
	switch {
	case id != "" && cs.ansCall != nil && id == cs.ansCall.ID:
		which = openAnswer
	case id != "" && slices.Contains(cs.laterAnswers, id):
		which = openLaterAnswer
	case name == AnswerToolName && id == "" && (cs.open == openAnswer || cs.open == openLaterAnswer):
		which = cs.open
	case name == AnswerToolName && cs.ansCall == nil:
		cs.ansCall = &ToolCall{ID: id, Type: "function", Function: FunctionCall{Name: name}}
		which = openAnswer
	case name == AnswerToolName:
		cs.laterAnswers = append(cs.laterAnswers, id)
		which = openLaterAnswer
	case id == "" && (cs.open == openAnswer || cs.open == openLaterAnswer):
		which = cs.open
	}
	cs.open = which
	switch which {
	case openAnswer:
		cs.ansCall.Function.Arguments += args
		if cs.answer.wrapped || cs.callerCalled || args == "" {
			return ChatEvent{}, false
		}
		return ChatEvent{Type: ChatContent, Text: args}, true
	case openLaterAnswer:
		return ChatEvent{}, false
	}
	cs.callerCalled = true
	cs.addToolPiece(id, name, args)
	return ChatEvent{Type: ChatToolCall, ToolCall: &ToolCallPiece{ID: id, Name: name, Args: args}}, true
}

// flushTool runs when a stream sent with the answer tool ends well. The
// content was held back, since beside a forced tool_choice it is a preamble
// and not the answer: it is delivered now when the reply called a tool of
// the caller's or made no call. An answer call was delivered as it came,
// except inside the wrapper, whose answer is delivered now.
func (cs *ChatStream) flushTool() (ChatEvent, bool) {
	var text string
	switch {
	case cs.callerCalled, cs.ansCall == nil:
		text = stripFinal(cs.raw.String())
	case cs.answer.wrapped:
		text, _ = cs.answer.answerText(cs.ansCall.Function.Arguments)
	}
	if text == "" {
		return ChatEvent{}, false
	}
	return ChatEvent{Type: ChatContent, Text: text}, true
}

// toolResponseText answers Response() of a stream sent with the answer tool:
// the answer call's arguments gathered so far when it is the only call, the
// held text otherwise. Neither is read, unwrapped or checked.
func (cs *ChatStream) toolResponseText() string {
	if cs.ansCall != nil && !cs.callerCalled {
		return cs.ansCall.Function.Arguments
	}
	return stripFinal(cs.raw.String())
}

// wholeTool takes in a stream request answered as one whole body when the
// request sent the answer tool: the reply is split as the read splits it,
// and the text the caller's events carry is the answer the read finds,
// before the check.
func (cs *ChatStream) wholeTool(whole *ChatResponse) string {
	cs.raw.WriteString(whole.Response)
	var others []ToolCall
	for _, c := range whole.ToolCalls {
		switch {
		case c.Function.Name != AnswerToolName:
			others = append(others, c)
		case cs.ansCall == nil:
			cs.ansCall = &c
		}
	}
	whole.ToolCalls = others
	cs.callerCalled = len(others) > 0
	switch {
	case cs.callerCalled:
		return stripFinal(whole.Response)
	case cs.ansCall != nil:
		text, _ := cs.answer.answerText(cs.ansCall.Function.Arguments)
		return text
	}
	return readDocument(whole.Response)
}

// gathered answers the reply a stream that ended well gathered, as received,
// for the read: the text with its marker, every tool call of the caller's
// and, with the tool delivery, the first answer call.
func (cs *ChatStream) gathered(resp *ChatResponse) {
	resp.Response = cs.raw.String()
	if cs.toolDelivery() && cs.ansCall != nil {
		resp.ToolCalls = append(resp.ToolCalls, *cs.ansCall)
	}
}

// wrapSchema answers the wrapper around the schema bytes b, byte for byte as
// the contract writes it.
func wrapSchema(b []byte) []byte {
	var w bytes.Buffer
	w.WriteString(`{"type":"object","required":["answer"],"additionalProperties":false,"properties":{"answer":`)
	w.Write(b)
	w.WriteString(`}}`)
	return w.Bytes()
}
