package plexon

import (
	"context"
	"fmt"
	"strings"
)

// RepairAttempt is an earlier answer of a call that sent repair calls
// ([ChatRequest.MaxRepairCalls]): the answer that was served and charged,
// and the problems that sent the next repair call.
type RepairAttempt struct {
	// Response is the answer as it was read, with its own usage and charge.
	// Its Repairs is empty.
	Response *ChatResponse
	// Problems are the places of that answer that did not match.
	Problems []SchemaProblem
}

// RepairError is a repair call that failed: a lost connection, an error the
// server answered, or a cancelled context. It ends the repairs. The call is
// not sent again.
//
// [Account.Chat] and [ChatStream.Collect] return Response beside the error,
// the last answer that was served, with the earlier ones in its Repairs. The
// error unwraps to Err, so errors.As finds an [*Error] the server sent. It
// does not match [ErrSchemaMismatch].
type RepairError struct {
	// Err is why the repair call failed.
	Err error
	// Response is the last answer that was served and charged.
	Response *ChatResponse
	// Problems are that answer's problems, the ones the failed call carried.
	Problems []SchemaProblem

	// n is the failed call's place among the repair calls, from 1.
	n int
}

// Error answers "plexon: repair call <n> failed: " and Err's text.
func (e *RepairError) Error() string {
	return fmt.Sprintf("plexon: repair call %d failed: %v", e.n, e.Err)
}

// Unwrap answers Err.
func (e *RepairError) Unwrap() error { return e.Err }

// repair sends the repair calls req asks for after an answer that missed its
// schema, each a plain call. Every repair request is built from req, the
// caller's own request, and the latest miss alone, so it does not grow with
// the attempts. It stops at the first answer that is not a miss (a match, or
// a call to a tool of the caller's), when the count is spent, or when a call
// fails. resp and err are the first answer as read.
//
// A miss on a reply that called a tool is never repaired, under either
// delivery. With the format delivery such a reply is still checked when it
// carries text, and its *SchemaError is returned, but the repair's history
// holds the answer as text alone and would drop the call.
func (a *Account) repair(ctx context.Context, req ChatRequest, resp *ChatResponse, err error) (*ChatResponse, error) {
	for n := 1; n <= req.MaxRepairCalls; n++ {
		se, ok := err.(*SchemaError)
		if !ok || len(resp.ToolCalls) > 0 {
			break
		}
		next, nextErr := a.repairOnce(ctx, se.RepairRequest(req))
		if next == nil {
			return resp, &RepairError{Err: nextErr, Response: resp, Problems: se.Problems, n: n}
		}
		attempts := resp.Repairs
		resp.Repairs = nil
		next.Repairs = append(attempts, RepairAttempt{Response: resp, Problems: se.Problems})
		resp, err = next, nextErr
	}
	return resp, err
}

// repairOnce sends one repair request. Its wire cannot be refused: it is the
// caller's request, which was sent already, with messages added.
func (a *Account) repairOnce(ctx context.Context, req ChatRequest) (*ChatResponse, error) {
	w, err := req.wire(false)
	if err != nil {
		return nil, err
	}
	return a.chatOnce(ctx, w)
}

// RepairRequest answers a copy of req that asks the model to answer again.
// Knowledge is left out and Messages is a new slice: req's own Messages,
// Tools and ResponseFormat are not touched.
//
// The form follows the answer that missed. An answer that came as text (the
// format delivery, or a reply that called no tool) is followed by the answer
// as an assistant message (left out when its text is empty) and a user
// message that names every problem. An answer that came as a call to the
// answer tool is followed by that call, as received, and a tool message for
// it that names every problem and asks for the call again. In both, every
// other field is as it was, the same ResponseFormat and Tools included.
//
// The held form replaces both when the answer says
// [ChatResponse.FormatHeld], req went out as the answer tool, the schema
// needed no wrapper, and req is not a [ModeSummarizer] call: the model holds
// a schema sent as response_format with no tools, so the repair is sent that
// way. Tools is nil, ToolChoice empty,
// and ResponseFormat a copy of req's with [DeliveryFormat]; the answer, an
// answer call's arguments included, goes back in the text form. The
// problems give paths and keywords, never a value of the answer.
//
// Use the result for the repair call only: the conversation goes on from
// your own messages and [ChatResponse.Message]. [ChatRequest.MaxRepairCalls]
// sends this same request for you. Sending it is a second call, charged
// like the first. A repair request carries no Knowledge; set it again, with
// Query, if the repair needs the passages; that call pays the fee again.
func (e *SchemaError) RepairRequest(req ChatRequest) ChatRequest {
	msgs := make([]Message, 0, len(req.Messages)+2)
	msgs = append(msgs, req.Messages...)
	held := e.heldFormat(req)
	if held != nil {
		req.Tools, req.ToolChoice, req.ResponseFormat = nil, "", held
	}
	switch {
	case held == nil && e.Response != nil && e.Response.answerCall != nil:
		call := *e.Response.answerCall
		msgs = append(msgs,
			Message{Role: RoleAssistant, ToolCalls: []ToolCall{call}},
			Message{Role: RoleTool, ToolCallID: call.ID, Name: AnswerToolName, Content: Content{Text: toolRepairText(e.Problems, e.Response.unwrapped)}})
	default:
		if e.Response != nil && e.Response.Response != "" {
			msgs = append(msgs, AssistantText(e.Response.Response))
		}
		msgs = append(msgs, UserText(repairText(e.Problems)))
	}
	req.Messages = msgs
	// The last message is the repair instruction: a search for its words
	// finds nothing useful and would charge the question's fee again.
	req.Knowledge = nil
	return req
}

// heldFormat answers the format of a repair in the held form (contract B3,
// B4), nil when the repair keeps the form its answer came in: the answer
// that missed says FormatHeld, req's delivery came out as the answer tool,
// the schema travelled without the wrapper, and req is not a summarizer
// call. A response_format is sent only for a schema whose root is an object,
// and the wrapper exists only as a tool, so a wrapped answer keeps the tool
// form. The server refuses a response_format on a summarizer call, so one
// sent as the answer tool by hand keeps the form its answer came in. The
// result is a new ResponseFormat with DeliveryFormat; req's own is never
// changed.
func (e *SchemaError) heldFormat(req ChatRequest) *ResponseFormat {
	f := req.ResponseFormat
	if f == nil || e.Response == nil || !e.Response.FormatHeld || req.Mode == ModeSummarizer {
		return nil
	}
	b, err := f.encode(!f.SkipCheck)
	if err != nil {
		// A request that cannot be sent keeps today's form, and its wire
		// refuses it.
		return nil
	}
	if tool, wrapped, _ := req.answerDelivery(b); !tool || wrapped {
		return nil
	}
	// Field by field, not *f: another call sharing f may be writing its
	// compiled schema, which is read only under formatMu.
	held := &ResponseFormat{Name: f.Name, Schema: f.Schema, Strict: f.Strict, SkipCheck: f.SkipCheck, Delivery: DeliveryFormat}
	formatMu.Lock()
	held.compiled = f.compiled
	formatMu.Unlock()
	return held
}

// toolRepairText is the tool message of a repair in the tool form. When the
// answer was taken out of the wrapper the model wrote the wrapper, so each
// path is given under /answer, the root as /answer itself.
func toolRepairText(problems []SchemaProblem, unwrapped bool) string {
	parts := make([]string, len(problems))
	for i, p := range problems {
		if unwrapped {
			parts[i] = "/answer" + p.Path + ": " + p.Message
		} else {
			parts[i] = p.String()
		}
	}
	return "Your previous answer did not match the required JSON schema. Problems: " +
		strings.Join(parts, "; ") +
		". Call " + AnswerToolName + " again with the corrected answer."
}
