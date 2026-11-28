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
// [ChatRequest.Tools] ([HostedTool.Tool]); when the model calls it, forward
// the call with [Account.RunToolCall].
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

// rpc makes one call to the hosted tools route. The route never streams and
// a call is free.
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
