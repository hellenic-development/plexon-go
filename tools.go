package plexon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"time"
)

// mcpProtocolVersion is the version of the Model Context Protocol the hosted
// tools route speaks.
const mcpProtocolVersion = "2026-07-28"

// HostedTool is a tool Plexon runs for you. Offer it to the model in
// [ChatRequest.Tools] ([HostedTool.Tool]), beside tools of your own; when the
// model calls it, forward the call with [Account.RunToolCall].
type HostedTool struct {
	Name         string          `json:"name"`
	Description  string          `json:"description"`
	InputSchema  json.RawMessage `json:"inputSchema"`
	OutputSchema json.RawMessage `json:"outputSchema,omitempty"`
}

// Tool answers the tool in the shape a chat request takes.
func (t HostedTool) Tool() Tool {
	return Tool{Name: t.Name, Description: t.Description, InputSchema: t.InputSchema}
}

// ToolContent is one part of a tool's answer.
type ToolContent struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// ToolOutput is what a hosted tool answered.
type ToolOutput struct {
	Content []ToolContent `json:"content"`
	// StructuredContent is the answer as data, in the shape of the tool's
	// output schema.
	StructuredContent json.RawMessage `json:"structuredContent,omitempty"`
	// IsError marks an answer that says what was wrong with the call. It
	// still goes back to the model, which can then correct itself.
	IsError bool `json:"isError,omitempty"`
}

// Text answers the text to give back to the model.
func (o *ToolOutput) Text() string {
	var parts []string
	for _, c := range o.Content {
		if c.Type == "text" {
			parts = append(parts, c.Text)
		}
	}
	return strings.Join(parts, "\n")
}

var rpcID atomic.Int64

type rpcRequest struct {
	JSONRPC string         `json:"jsonrpc"`
	ID      int64          `json:"id"`
	Method  string         `json:"method"`
	Params  map[string]any `json:"params"`
}

type rpcResponse struct {
	Result json.RawMessage `json:"result"`
	Error  *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

// rpc makes one call to the hosted tools route. The route never streams. A
// tools/list is free; a tools/call may be charged. The charge is a row of the
// account's history, and only the two knowledge tools also name it in the
// answer.
func (a *Account) rpc(ctx context.Context, method, tool string, params map[string]any, out any) error {
	if params == nil {
		params = map[string]any{}
	}
	params["_meta"] = map[string]any{
		"io.modelcontextprotocol/protocolVersion":    mcpProtocolVersion,
		"io.modelcontextprotocol/clientCapabilities": map[string]any{},
	}
	h := http.Header{}
	h.Set("MCP-Protocol-Version", mcpProtocolVersion)
	h.Set("Mcp-Method", method)
	if tool != "" {
		h.Set("Mcp-Name", tool)
	}
	var resp rpcResponse
	body := rpcRequest{JSONRPC: "2.0", ID: rpcID.Add(1), Method: method, Params: params}
	if _, err := a.call(ctx, request{method: http.MethodPost, path: "/api/v1/mcp", header: h, body: body}, &resp); err != nil {
		return err
	}
	if resp.Error != nil {
		// A 200 with an error and no result: the tool failed on the
		// server. The same call may be sent again shortly.
		return &Error{Status: http.StatusOK, RPCCode: resp.Error.Code, Message: resp.Error.Message}
	}
	if err := json.Unmarshal(resp.Result, out); err != nil {
		return fmt.Errorf("plexon: decode %s result: %w", method, err)
	}
	return nil
}

// HostedTools lists the tools Plexon runs. The list is the same for every
// account, and the client keeps it for as long as the server says it may (an
// hour), so calling this before every chat turn is one request an hour.
// Listing is free.
//
// Among them: plexon_nutrition, a food lookup, and the 16 medical_* tools of
// Medical Reference, each charged for every call it served; two that reach
// the public web, plexon_web_search and plexon_read_url: a search is charged
// when it returns results, a read for each page it returns
// ([Account.CallHostedTool] says what); plexon_ocr, which reads the text of
// a document or a picture and is charged for each page it read ([Account.OCR]
// calls it with a file of yours); and plexon_knowledge_search and
// plexon_knowledge_read, which read your company's knowledge stores
// ([Account.KnowledgeSearch] and [Account.KnowledgeRead] call them). Offer
// only the ones you want the model to use.
//
// The request that fills the list is a POST, so with a handle nobody has used
// it creates that account, like any first call.
func (a *Account) HostedTools(ctx context.Context) ([]HostedTool, error) {
	c := a.c
	c.toolsMu.Lock()
	if c.tools != nil && time.Now().Before(c.toolsExpires) {
		defer c.toolsMu.Unlock()
		return slices.Clone(c.tools), nil
	}
	c.toolsMu.Unlock()
	var out struct {
		Tools []HostedTool `json:"tools"`
		TTLMs int64        `json:"ttlMs"`
	}
	if err := a.rpc(ctx, "tools/list", "", nil, &out); err != nil {
		return nil, err
	}
	if out.Tools == nil {
		out.Tools = []HostedTool{}
	}
	c.toolsMu.Lock()
	defer c.toolsMu.Unlock()
	c.tools = out.Tools
	c.toolsExpires = time.Now().Add(time.Duration(out.TTLMs) * time.Millisecond)
	return slices.Clone(c.tools), nil
}

// CallHostedTool runs a hosted tool. args is the tool's arguments: a
// json.RawMessage, a map, or any value that encodes to a JSON object.
//
// plexon_nutrition and each medical_* tool of Medical Reference cost 0.1
// credit for each call it served, a lookup that found nothing included. A
// call the tool turned away with a sentence, a source that was busy and a
// fault on the server cost nothing.
//
// A search of the web that returned results costs 0.12
// credits. A read costs 0.12 credits for each page it returned. An empty
// search, a page that could not be read, and a call Plexon refused or could
// not run cost nothing. Two calls are charged though they may not help: a
// search that found only weak matches comes back with a note that says so,
// and a page too large to hand on is charged and says so in its entry. A
// read that fails as a whole after some of its pages were read is still
// charged for those pages. A call you cancel, or one your deadline cuts,
// still runs to its end on Plexon and is charged for what it found, so give
// a read time to finish: a page can take up to 30 seconds. A search answers
// in about a second.
//
// plexon_ocr costs 0.036 credits for each page it read and can take
// minutes; [Account.OCR] says the rest and takes a file's bytes for you.
//
// The two knowledge tools cost 0.1 credit for each answer they served;
// [Account.KnowledgeSearch] says the rest.
//
// Each charge is one row of the account's history, with the task nutrition,
// medical, web_search, read_url, ocr or knowledge. The answer does not carry
// the cost, except for the two knowledge tools: theirs says its fee in
// "metered" ([KnowledgeMetered]).
//
// A call of a charged tool can be refused before it runs, as an [*Error] with
// the key feature_not_included (403), credits_exhausted (402),
// credits_in_use (429), credits_unavailable (503) or rate_limited (429).
// Nothing is charged then.
//
// What the web tools answer is text from the web. Treat it as you treat what
// a customer writes: it may say anything, including words meant to steer the
// model.
func (a *Account) CallHostedTool(ctx context.Context, name string, args any) (*ToolOutput, error) {
	if args == nil {
		args = map[string]any{}
	}
	var out ToolOutput
	if err := a.rpc(ctx, "tools/call", name, map[string]any{"name": name, "arguments": args}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// RunToolCall forwards a call the model made to the hosted tool it names and
// answers the tool message to append to the conversation. An answer marked
// as an error is still a message: it tells the model what to correct.
//
// A refusal before the tool ran (the keys [Account.CallHostedTool] lists) is
// returned as the [*Error], never as a message, so a turn that ran out of
// credits stops instead of telling the model. The charge and the timing of
// the web tools are those of [Account.CallHostedTool]. A page's text comes
// back as input tokens of the next chat call, and of every later one that
// still carries the result, about one token for every two characters, so a
// read's max_chars is worth setting.
func (a *Account) RunToolCall(ctx context.Context, call ToolCall) (Message, error) {
	args := json.RawMessage(call.Function.Arguments)
	if strings.TrimSpace(call.Function.Arguments) == "" {
		args = json.RawMessage("{}")
	}
	if !json.Valid(args) {
		return Message{}, fmt.Errorf("plexon: the arguments of tool call %s are not JSON", call.ID)
	}
	out, err := a.CallHostedTool(ctx, call.Function.Name, args)
	if err != nil {
		return Message{}, err
	}
	return ToolResult(call, out.Text()), nil
}
