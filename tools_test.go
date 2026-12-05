package plexon_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	"github.com/hellenic-development/plexon-go"
	"github.com/hellenic-development/plexon-go/internal/fakeserver"
)

// golden reads one of the server's pinned hosted tool answers under testdata/
// (a whole JSON-RPC response) and answers it compacted, with its result's
// content text when it has one.
func golden(t *testing.T, name string) (body, text string) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := json.Compact(&buf, b); err != nil {
		t.Fatal(err)
	}
	var v struct {
		Result struct {
			Content []struct{ Text string } `json:"content"`
		} `json:"result"`
	}
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatal(err)
	}
	if len(v.Result.Content) > 0 {
		text = v.Result.Content[0].Text
	}
	return buf.String(), text
}

func TestHostedToolsDecodesTheWebToolsList(t *testing.T) {
	c, fs := newClient(t, companyKey)
	list, _ := golden(t, "hosted_web_tools_list.json")
	fs.On("POST /api/v1/mcp", fakeserver.JSON(200, list))
	var want struct {
		Result struct {
			Tools []struct {
				Name        string          `json:"name"`
				InputSchema json.RawMessage `json:"inputSchema"`
			} `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(list), &want); err != nil {
		t.Fatal(err)
	}
	acct := c.Account("cust-4821")

	for range 2 { // the second read comes from the cache the real ttlMs allows
		tools, err := acct.HostedTools(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for i, tl := range tools {
			names = append(names, tl.Name)
			if tl.Description == "" {
				t.Errorf("%s has no description", tl.Name)
			}
			b, err := json.Marshal(tl.Tool())
			if err != nil {
				t.Fatal(err)
			}
			var chat struct {
				Name        string          `json:"name"`
				InputSchema json.RawMessage `json:"inputSchema"`
			}
			if err := json.Unmarshal(b, &chat); err != nil {
				t.Fatal(err)
			}
			if chat.Name != tl.Name || !bytes.Equal(chat.InputSchema, want.Result.Tools[i].InputSchema) {
				t.Errorf("%s in the chat shape: %s\nwant schema %s", tl.Name, b, want.Result.Tools[i].InputSchema)
			}
		}
		var wantNames []string
		for _, w := range want.Result.Tools {
			wantNames = append(wantNames, w.Name)
		}
		if !slices.Equal(names, wantNames) {
			t.Fatalf("tools = %v\nwant %v", names, wantNames)
		}
		for _, w := range []string{"plexon_nutrition", "plexon_read_url", "plexon_web_search"} {
			if !slices.Contains(names, w) {
				t.Errorf("%s is not listed", w)
			}
		}
		checkKnowledgeTool(t, tools, plexon.KnowledgeSearchTool, []string{"max_results", "queries", "query", "stores"}, []string{"query"})
		checkKnowledgeTool(t, tools, plexon.KnowledgeReadTool, []string{"after", "before", "document", "max_chars", "page", "ref", "store"}, nil)
	}
	if n := len(fs.Requests()); n != 1 {
		t.Errorf("the list was fetched %d times", n)
	}
}

// checkKnowledgeTool fails the test unless the list holds the named tool with
// exactly these arguments, of which exactly these are required. The list is
// the server's own file, so a renamed tool or argument turns this red.
func checkKnowledgeTool(t *testing.T, tools []plexon.HostedTool, name string, args, required []string) {
	t.Helper()
	i := slices.IndexFunc(tools, func(tl plexon.HostedTool) bool { return tl.Name == name })
	if i < 0 {
		t.Errorf("%s is not listed", name)
		return
	}
	b, err := json.Marshal(tools[i].Tool())
	if err != nil {
		t.Fatal(err)
	}
	var tool struct {
		InputSchema struct {
			Properties map[string]json.RawMessage `json:"properties"`
			Required   []string                   `json:"required"`
		} `json:"inputSchema"`
	}
	if err := json.Unmarshal(b, &tool); err != nil {
		t.Fatal(err)
	}
	got := slices.Sorted(maps.Keys(tool.InputSchema.Properties))
	if !slices.Equal(got, args) {
		t.Errorf("%s takes %v, want %v", name, got, args)
	}
	if !slices.Equal(tool.InputSchema.Required, required) {
		t.Errorf("%s requires %v, want %v", name, tool.InputSchema.Required, required)
	}
}

func TestCallHostedWebTools(t *testing.T) {
	for _, tc := range []struct {
		tool, golden string
		args         map[string]any
	}{
		{"plexon_web_search", "hosted_web_search_result.json", map[string]any{"query": "go release history", "count": 3}},
		{"plexon_read_url", "hosted_read_url_result.json", map[string]any{"urls": []any{"https://example.com/a", "https://example.com/b", "https://example.com/missing"}, "max_chars": 2000}},
	} {
		t.Run(tc.tool, func(t *testing.T) {
			c, fs := newClient(t, companyKey)
			body, text := golden(t, tc.golden)
			fs.On("POST /api/v1/mcp", fakeserver.JSON(200, body))

			out, err := c.Account("cust-4821").CallHostedTool(context.Background(), tc.tool, tc.args)
			if err != nil {
				t.Fatal(err)
			}
			if out.IsError || text == "" || out.Text() != text {
				t.Errorf("isError %v, text %.200q\nwant %.200q", out.IsError, out.Text(), text)
			}
			var fromText, structured any
			if err := json.Unmarshal([]byte(out.Text()), &fromText); err != nil {
				t.Fatalf("the text is not JSON: %v", err)
			}
			if err := json.Unmarshal(out.StructuredContent, &structured); err != nil {
				t.Fatalf("structured content: %v", err)
			}
			if !reflect.DeepEqual(fromText, structured) {
				t.Error("the structured content is not the value of the text")
			}

			sent := fs.Last()
			if sent.Header.Get("Mcp-Method") != "tools/call" || sent.Header.Get("Mcp-Name") != tc.tool || sent.Header.Get("MCP-Protocol-Version") != "2026-07-28" || sent.Header.Get("X-Plexon-Handle") != "cust-4821" {
				t.Errorf("headers = %v", sent.Header)
			}
			params := sent.JSON(t)["params"].(map[string]any)
			wantArgs, _ := json.Marshal(tc.args)
			gotArgs, _ := json.Marshal(params["arguments"])
			if params["name"] != tc.tool || string(gotArgs) != string(wantArgs) {
				t.Errorf("params = %v", params)
			}
		})
	}
}

func TestRunToolCallForwardsAWebSearch(t *testing.T) {
	c, fs := newClient(t, companyKey)
	body, text := golden(t, "hosted_web_search_result.json")
	fs.On("POST /api/v1/mcp", fakeserver.JSON(200, body))

	call := plexon.ToolCall{ID: "call_7", Type: "function", Function: plexon.FunctionCall{Name: "plexon_web_search", Arguments: `{"query":"go release history"}`}}
	msg, err := c.Account("cust-4821").RunToolCall(context.Background(), call)
	if err != nil {
		t.Fatal(err)
	}
	if msg.Role != plexon.RoleTool || msg.ToolCallID != "call_7" || msg.Name != "plexon_web_search" || msg.Content.Text != text {
		t.Errorf("message = %+v", msg)
	}
	if fs.Last().Header.Get("Mcp-Name") != "plexon_web_search" {
		t.Errorf("headers = %v", fs.Last().Header)
	}
}

func TestAWebToolRefusedBeforeItRuns(t *testing.T) {
	for _, tc := range []struct {
		status    int
		key       plexon.ErrorKey
		message   string
		sentinel  error
		retryable bool
	}{
		{402, plexon.KeyCreditsExhausted, "You have no credits left. Buy credits to continue.", plexon.ErrCreditsExhausted, false},
		{429, plexon.KeyCreditsInUse, "Every credit is held by calls still running.", plexon.ErrCreditsInUse, true},
		{403, plexon.KeyFeatureNotIncluded, "This tool is for pay as you go accounts.", nil, false},
	} {
		t.Run(string(tc.key), func(t *testing.T) {
			c, fs := newClient(t, companyKey)
			fs.On("POST /api/v1/mcp", fakeserver.Error(tc.status, string(tc.key), tc.message))
			acct := c.Account("cust-4821")
			ctx := context.Background()

			check := func(how string, err error) {
				t.Helper()
				var pe *plexon.Error
				if !errors.As(err, &pe) || pe.Status != tc.status || pe.Key != tc.key || pe.Message != tc.message || pe.Retryable() != tc.retryable {
					t.Fatalf("%s: err = %#v", how, err)
				}
				if tc.sentinel != nil && !errors.Is(err, tc.sentinel) {
					t.Errorf("%s: errors.Is(%v, %v) is false", how, err, tc.sentinel)
				}
			}
			out, err := acct.CallHostedTool(ctx, "plexon_read_url", map[string]any{"urls": []string{"https://example.com"}})
			if out != nil {
				t.Errorf("a refusal answered an output: %+v", out)
			}
			check("CallHostedTool", err)

			call := plexon.ToolCall{ID: "call_1", Type: "function", Function: plexon.FunctionCall{Name: "plexon_web_search", Arguments: `{"query":"bakery opening hours"}`}}
			msg, err := acct.RunToolCall(ctx, call)
			if msg.Role != "" || msg.Content.Text != "" {
				t.Errorf("a refusal became a tool message: %+v", msg)
			}
			check("RunToolCall", err)
		})
	}
}

func TestAWebToolErrorResultIsStillAToolMessage(t *testing.T) {
	c, fs := newClient(t, companyKey)
	fs.On("POST /api/v1/mcp", fakeserver.JSON(200, `{"jsonrpc":"2.0","id":1,"result":{"content":[{"type":"text","text":"urls is empty. Send 1 to 5 addresses."}],"isError":true}}`))

	call := plexon.ToolCall{ID: "call_2", Type: "function", Function: plexon.FunctionCall{Name: "plexon_read_url", Arguments: `{"urls":[]}`}}
	msg, err := c.Account("cust-4821").RunToolCall(context.Background(), call)
	if err != nil {
		t.Fatal(err)
	}
	if msg.Role != plexon.RoleTool || msg.ToolCallID != "call_2" || msg.Name != "plexon_read_url" || msg.Content.Text != "urls is empty. Send 1 to 5 addresses." {
		t.Errorf("message = %+v", msg)
	}
}
