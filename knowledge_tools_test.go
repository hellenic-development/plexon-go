package plexon_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/hellenic-development/plexon-go"
	"github.com/hellenic-development/plexon-go/internal/fakeserver"
)

// Two of the server's sentences, word for word (msgKnowledgeStaleRef and
// msgKnowledgeNoCaller of server/internal/hostedtools/knowledge.go).
const (
	knowledgeStaleRef = "This ref no longer resolves. Its document was changed or removed, or the ref was not copied whole. Search again and use a ref from the new results."
	knowledgeNoCaller = "This tool reads a company's knowledge stores and answers only a call made with a company key. It cannot be used on this call."
)

// goldenStructured answers the structuredContent of a pinned answer under
// testdata/, decoded with no type, so a test can hold a typed result to every
// member the server wrote.
func goldenStructured(t *testing.T, name string) map[string]any {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	var v struct {
		Result struct {
			StructuredContent map[string]any `json:"structuredContent"`
		} `json:"result"`
	}
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatal(err)
	}
	if v.Result.StructuredContent == nil {
		t.Fatalf("%s has no structuredContent", name)
	}
	return v.Result.StructuredContent
}

// sameMembers fails when the typed result, written back as JSON, does not
// hold exactly the members of want with the same values. A misspelled tag
// shows up here: the member stays zero after the decode and is then left
// out, or written under another name.
func sameMembers(t *testing.T, got any, want map[string]any) {
	t.Helper()
	b, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	var back map[string]any
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	for k, w := range want {
		if g, ok := back[k]; !ok {
			t.Errorf("member %q was lost in the decode", k)
		} else if !reflect.DeepEqual(g, w) {
			t.Errorf("member %q = %v, want %v", k, g, w)
		}
	}
	for k := range back {
		if _, ok := want[k]; !ok {
			t.Errorf("member %q is not in the answer", k)
		}
	}
}

// sentArgs answers the arguments of the last tools/call the fake received,
// after checking its headers and the tool it names.
func sentArgs(t *testing.T, fs *fakeserver.Server, tool, handle string) map[string]any {
	t.Helper()
	sent := fs.Last()
	if sent.Header.Get("Mcp-Method") != "tools/call" || sent.Header.Get("Mcp-Name") != tool || sent.Header.Get("X-Plexon-Handle") != handle {
		t.Errorf("headers = %v", sent.Header)
	}
	params := sent.JSON(t)["params"].(map[string]any)
	if params["name"] != tool {
		t.Errorf("params name = %v, want %s", params["name"], tool)
	}
	args, ok := params["arguments"].(map[string]any)
	if !ok {
		t.Fatalf("arguments = %#v, want an object", params["arguments"])
	}
	return args
}

func checkKnowledgeFee(t *testing.T, m *plexon.KnowledgeMetered) {
	t.Helper()
	if m == nil || m.CostMicrocredits != 100000 || m.Credits() != 0.1 {
		t.Errorf("metered = %+v, want 100000 microcredits, 0.1 credit", m)
	}
}

func TestKnowledgeSearchSendsTheArgumentsAndDecodesTheGolden(t *testing.T) {
	c, fs := newClient(t, companyKey)
	body, _ := golden(t, "hosted_knowledge_search_result.json")
	fs.On("POST /api/v1/mcp", fakeserver.JSON(200, body))

	req := plexon.KnowledgeSearchRequest{
		Query:      "single kayak price per hour",
		Queries:    []string{"one seat kayak hire rate", "kayak hourly price"},
		Stores:     []string{" Harbour-Kayaks ", "corner-bakery", "a1b2c3d4-0000-4000-8000-000000000001"},
		MaxResults: 3,
	}
	res, err := c.Account("cust-4821").KnowledgeSearch(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}

	args := sentArgs(t, fs, plexon.KnowledgeSearchTool, "cust-4821")
	want := map[string]any{
		"query":       "single kayak price per hour",
		"queries":     []any{"one seat kayak hire rate", "kayak hourly price"},
		"stores":      []any{" Harbour-Kayaks ", "corner-bakery", "a1b2c3d4-0000-4000-8000-000000000001"},
		"max_results": float64(3),
	}
	if !reflect.DeepEqual(args, want) {
		t.Errorf("arguments = %v\nwant %v", args, want)
	}

	sameMembers(t, res, goldenStructured(t, "hosted_knowledge_search_result.json"))
	checkKnowledgeFee(t, res.Metered)
	if len(res.Results) != 2 || res.Results[0].Ref != "kp_kayak_single_hour" || res.Results[1].Similar != 2 || res.Results[0].Score != 0.812 {
		t.Errorf("results = %+v", res.Results)
	}
}

func TestKnowledgeSearchSendsOnlyWhatIsSet(t *testing.T) {
	c, fs := newClient(t, companyKey)
	body, _ := golden(t, "hosted_knowledge_search_result.json")
	fs.On("POST /api/v1/mcp", fakeserver.JSON(200, body))

	if _, err := c.Account("a").KnowledgeSearch(context.Background(), plexon.KnowledgeSearchRequest{Query: "kayak"}); err != nil {
		t.Fatal(err)
	}
	if args := sentArgs(t, fs, plexon.KnowledgeSearchTool, "a"); !reflect.DeepEqual(args, map[string]any{"query": "kayak"}) {
		t.Errorf("arguments = %v, want the query alone", args)
	}
}

func TestKnowledgeSearchRefusesAnEmptyQueryBeforeSending(t *testing.T) {
	c, fs := newClient(t, companyKey)
	acct := c.Account("a")
	for _, q := range []string{"", "   ", "\t\n "} {
		if _, err := acct.KnowledgeSearch(context.Background(), plexon.KnowledgeSearchRequest{Query: q, Stores: []string{"harbour-kayaks"}}); err == nil {
			t.Errorf("query %q: want an error", q)
		}
	}
	if n := len(fs.Requests()); n != 0 {
		t.Errorf("%d requests were sent for a search with nothing to look for", n)
	}
}

// emptyFind is the search golden's envelope with a served answer that found
// nothing. The words are invented.
func emptyFind(t *testing.T, results any) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "hosted_knowledge_search_result.json"))
	if err != nil {
		t.Fatal(err)
	}
	var env map[string]any
	if err := json.Unmarshal(b, &env); err != nil {
		t.Fatal(err)
	}
	sc := map[string]any{
		"query":   "boat shed opening hours on a holiday",
		"note":    "Nothing found. Try other words, or the terms the documents themselves would use.",
		"metered": map[string]any{"cost_microcredits": 100000},
	}
	if results != nil {
		sc["results"] = results
	}
	text, err := json.Marshal(sc)
	if err != nil {
		t.Fatal(err)
	}
	result := env["result"].(map[string]any)
	result["structuredContent"] = sc
	result["content"] = []any{map[string]any{"type": "text", "text": string(text)}}
	out, err := json.Marshal(env)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

func TestKnowledgeSearchEmptyFindIsServedAndCharged(t *testing.T) {
	for name, results := range map[string]any{"empty list": []any{}, "no member": nil} {
		t.Run(name, func(t *testing.T) {
			c, fs := newClient(t, companyKey)
			fs.On("POST /api/v1/mcp", fakeserver.JSON(200, emptyFind(t, results)))

			res, err := c.Account("a").KnowledgeSearch(context.Background(), plexon.KnowledgeSearchRequest{Query: "boat shed opening hours on a holiday"})
			if err != nil {
				t.Fatal(err)
			}
			if res.Results == nil || len(res.Results) != 0 {
				t.Errorf("results = %#v, want an empty list, never nil", res.Results)
			}
			if !strings.HasPrefix(res.Note, "Nothing found.") {
				t.Errorf("note = %q", res.Note)
			}
			checkKnowledgeFee(t, res.Metered)
		})
	}
}

func TestKnowledgeReadDecodesEveryKind(t *testing.T) {
	for _, tc := range []struct {
		golden string
		req    plexon.KnowledgeReadRequest
		args   map[string]any
		kind   plexon.KnowledgeReadKind
	}{
		{
			"hosted_knowledge_read_passages_result.json",
			plexon.KnowledgeReadRequest{Ref: "kp_kayak_single_hour", Before: 1, After: 1, MaxChars: 2000},
			map[string]any{"ref": "kp_kayak_single_hour", "before": float64(1), "after": float64(1), "max_chars": float64(2000)},
			plexon.KnowledgeReadPassages,
		},
		{
			"hosted_knowledge_read_outline_result.json",
			plexon.KnowledgeReadRequest{Store: "harbour-kayaks", Document: "rentals/price-list.md"},
			map[string]any{"store": "harbour-kayaks", "document": "rentals/price-list.md"},
			plexon.KnowledgeReadOutline,
		},
		{
			"hosted_knowledge_read_page_result.json",
			plexon.KnowledgeReadRequest{Store: "harbour-kayaks", Document: "rentals/price-list.md", Page: 1, MaxChars: 500},
			map[string]any{"store": "harbour-kayaks", "document": "rentals/price-list.md", "page": float64(1), "max_chars": float64(500)},
			plexon.KnowledgeReadPage,
		},
		{
			"hosted_knowledge_read_documents_result.json",
			plexon.KnowledgeReadRequest{Store: "harbour-kayaks"},
			map[string]any{"store": "harbour-kayaks"},
			plexon.KnowledgeReadDocuments,
		},
		{
			"hosted_knowledge_read_stores_result.json",
			plexon.KnowledgeReadRequest{},
			map[string]any{},
			plexon.KnowledgeReadStores,
		},
	} {
		t.Run(string(tc.kind), func(t *testing.T) {
			c, fs := newClient(t, companyKey)
			body, _ := golden(t, tc.golden)
			fs.On("POST /api/v1/mcp", fakeserver.JSON(200, body))

			res, err := c.Account("cust-4821").KnowledgeRead(context.Background(), tc.req)
			if err != nil {
				t.Fatal(err)
			}
			if args := sentArgs(t, fs, plexon.KnowledgeReadTool, "cust-4821"); !reflect.DeepEqual(args, tc.args) {
				t.Errorf("arguments = %v, want %v", args, tc.args)
			}
			sameMembers(t, res, goldenStructured(t, tc.golden))
			checkKnowledgeFee(t, res.Metered)
			if k := res.Kind(); k != tc.kind {
				t.Errorf("Kind() = %q, want %q", k, tc.kind)
			}
		})
	}
}

// served wraps structured content in a served answer, its text the same JSON.
func served(t *testing.T, sc map[string]any) string {
	t.Helper()
	text, err := json.Marshal(sc)
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": 1,
		"result": map[string]any{"content": []any{map[string]any{"type": "text", "text": string(text)}}, "structuredContent": sc},
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// The goldens carry no cut answer, so these invented ones hold the members
// only a cut answer has: a hit's truncated, and a read's truncated, total and
// note.
func TestKnowledgeCutAnswersKeepEveryMember(t *testing.T) {
	metered := map[string]any{"cost_microcredits": float64(100000)}
	t.Run("search", func(t *testing.T) {
		sc := map[string]any{
			"query": "winter opening hours",
			"results": []any{map[string]any{
				"ref": "kp_bakery_hours", "store": "corner-bakery", "document": "hours.md",
				"path": []any{"hours", "Winter"}, "text": "From November the bakery opens at seven.",
				"score": 0.5, "match": []any{"winter", "opening"}, "truncated": true,
			}},
			"metered": metered,
		}
		c, fs := newClient(t, companyKey)
		fs.On("POST /api/v1/mcp", fakeserver.JSON(200, served(t, sc)))
		res, err := c.Account("a").KnowledgeSearch(context.Background(), plexon.KnowledgeSearchRequest{Query: "winter opening hours"})
		if err != nil {
			t.Fatal(err)
		}
		sameMembers(t, res, sc)
		if !res.Results[0].Truncated || res.Results[0].Key != "" {
			t.Errorf("hit = %+v", res.Results[0])
		}
	})
	t.Run("outline", func(t *testing.T) {
		sc := map[string]any{
			"store": "corner-bakery", "document": "breads.md",
			"outline":   []any{map[string]any{"path": []any{"breads", "Rye"}, "ref": "kp_rye", "chars": float64(90)}},
			"pages":     float64(4),
			"total":     float64(260),
			"truncated": true,
			"note":      "The outline is long, so only its first 200 entries are shown. Read the document by page to see all of it.",
			"metered":   metered,
		}
		c, fs := newClient(t, companyKey)
		fs.On("POST /api/v1/mcp", fakeserver.JSON(200, served(t, sc)))
		res, err := c.Account("a").KnowledgeRead(context.Background(), plexon.KnowledgeReadRequest{Store: "corner-bakery", Document: "breads.md"})
		if err != nil {
			t.Fatal(err)
		}
		sameMembers(t, res, sc)
		if res.Kind() != plexon.KnowledgeReadOutline || !res.Truncated || res.Total != 260 {
			t.Errorf("result = %+v", res)
		}
	})
	t.Run("empty store", func(t *testing.T) {
		sc := map[string]any{
			"store": "corner-bakery", "documents": []any{},
			"note":    "This store has no documents that can be read, so there is nothing to search in it.",
			"metered": metered,
		}
		c, fs := newClient(t, companyKey)
		fs.On("POST /api/v1/mcp", fakeserver.JSON(200, served(t, sc)))
		res, err := c.Account("a").KnowledgeRead(context.Background(), plexon.KnowledgeReadRequest{Store: "corner-bakery"})
		if err != nil {
			t.Fatal(err)
		}
		sameMembers(t, res, sc)
		if res.Kind() != plexon.KnowledgeReadDocuments {
			t.Errorf("Kind() = %q", res.Kind())
		}
	})
}

func TestKnowledgeReadPageTextIsDecoded(t *testing.T) {
	c, fs := newClient(t, companyKey)
	body, _ := golden(t, "hosted_knowledge_read_page_result.json")
	fs.On("POST /api/v1/mcp", fakeserver.JSON(200, body))

	res, err := c.Account("a").KnowledgeRead(context.Background(), plexon.KnowledgeReadRequest{Store: "harbour-kayaks", Document: "rentals/price-list.md", Page: 1})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(res.Text, "price-list > Prices\n") || res.Page != 1 || res.Pages != 1 {
		t.Errorf("page = %d of %d, text %.60q", res.Page, res.Pages, res.Text)
	}
}

func TestKnowledgeReadKindOfNothing(t *testing.T) {
	var nilResult *plexon.KnowledgeReadResult
	if k := nilResult.Kind(); k != "" {
		t.Errorf("nil Kind() = %q", k)
	}
	if k := (&plexon.KnowledgeReadResult{Note: "x"}).Kind(); k != "" {
		t.Errorf("empty Kind() = %q", k)
	}
	// An outline also carries pages; only a page carries page.
	if k := (&plexon.KnowledgeReadResult{Outline: []plexon.KnowledgeOutlineEntry{}, Pages: 3}).Kind(); k != plexon.KnowledgeReadOutline {
		t.Errorf("an empty outline with pages: Kind() = %q", k)
	}
	if k := (&plexon.KnowledgeReadResult{Documents: []plexon.KnowledgeDocumentEntry{}, Note: "This store has no documents that can be read, so there is nothing to search in it."}).Kind(); k != plexon.KnowledgeReadDocuments {
		t.Errorf("an empty store: Kind() = %q", k)
	}
}

func TestKnowledgeMeteredCreditsOnNil(t *testing.T) {
	var m *plexon.KnowledgeMetered
	if m.Credits() != 0 {
		t.Errorf("nil Credits() = %v", m.Credits())
	}
	if got := (&plexon.KnowledgeMetered{CostMicrocredits: 156250}).Credits(); got != 0.15625 {
		t.Errorf("Credits() = %v", got)
	}
}

func refusalBody(sentence string) string {
	b, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": 1,
		"result": map[string]any{"content": []any{map[string]any{"type": "text", "text": sentence}}, "isError": true},
	})
	return string(b)
}

func checkToolError(t *testing.T, err error, tool, sentence string) {
	t.Helper()
	var te *plexon.ToolError
	if !errors.As(err, &te) || te.Tool != tool || te.Message != sentence || !strings.Contains(err.Error(), sentence) {
		t.Fatalf("got %v, want the tool's sentence as a ToolError", err)
	}
	var pe *plexon.Error
	if errors.As(err, &pe) {
		t.Error("a tool's own sentence is not an *Error: the call was served")
	}
}

func TestKnowledgeReadStaleRefIsAToolError(t *testing.T) {
	c, fs := newClient(t, companyKey)
	fs.On("POST /api/v1/mcp", fakeserver.JSON(200, refusalBody(knowledgeStaleRef)))

	res, err := c.Account("a").KnowledgeRead(context.Background(), plexon.KnowledgeReadRequest{Ref: "kp_gone"})
	if res != nil {
		t.Errorf("a refusal answered a result: %+v", res)
	}
	checkToolError(t, err, plexon.KnowledgeReadTool, knowledgeStaleRef)
}

// A user key on a pay as you go plan passes the plan gate and the tool
// refuses it; a user key on another plan is refused before the tool, with
// feature_not_included (TestKnowledgeRefusalBeforeTheToolIsAnError).
func TestKnowledgeSearchWithAUserKeyIsSentAndRefusedByTheTool(t *testing.T) {
	c, fs := newClient(t, userKey)
	fs.On("POST /api/v1/mcp", fakeserver.JSON(200, refusalBody(knowledgeNoCaller)))

	_, err := c.Self().KnowledgeSearch(context.Background(), plexon.KnowledgeSearchRequest{Query: "kayak"})
	if n := len(fs.Requests()); n != 1 {
		t.Fatalf("%d requests, want the call sent", n)
	}
	sentArgs(t, fs, plexon.KnowledgeSearchTool, "")
	checkToolError(t, err, plexon.KnowledgeSearchTool, knowledgeNoCaller)
}

func TestKnowledgeRefusalBeforeTheToolIsAnError(t *testing.T) {
	t.Run("credits_exhausted", func(t *testing.T) {
		c, fs := newClient(t, companyKey)
		fs.On("POST /api/v1/mcp", fakeserver.Error(402, "credits_exhausted", "You have no credits left. Buy credits to continue."))
		_, err := c.Account("a").KnowledgeSearch(context.Background(), plexon.KnowledgeSearchRequest{Query: "kayak"})
		var pe *plexon.Error
		var te *plexon.ToolError
		if !errors.Is(err, plexon.ErrCreditsExhausted) || !errors.As(err, &pe) || pe.Status != 402 || errors.As(err, &te) {
			t.Fatalf("got %#v, want credits_exhausted as an *Error", err)
		}
	})
	t.Run("feature_not_included", func(t *testing.T) {
		c, fs := newClient(t, userKey)
		fs.On("POST /api/v1/mcp", fakeserver.Error(403, "feature_not_included", "This tool is not part of your plan."))
		_, err := c.Self().KnowledgeSearch(context.Background(), plexon.KnowledgeSearchRequest{Query: "kayak"})
		var pe *plexon.Error
		var te *plexon.ToolError
		if !errors.As(err, &pe) || pe.Key != plexon.KeyFeatureNotIncluded || pe.Status != 403 || errors.As(err, &te) {
			t.Fatalf("got %#v, want feature_not_included as an *Error", err)
		}
	})
	t.Run("rate_limited", func(t *testing.T) {
		c, fs := newClient(t, companyKey)
		fs.On("POST /api/v1/mcp", fakeserver.JSON(429, `{"error":"rate_limited","message":"Too many calls. Try again in a few seconds.","code":429}`, "Retry-After: 5"))
		_, err := c.Account("a").KnowledgeRead(context.Background(), plexon.KnowledgeReadRequest{})
		var pe *plexon.Error
		if !errors.Is(err, plexon.ErrRateLimited) || !errors.As(err, &pe) || pe.RetryAfter.Seconds() != 5 {
			t.Fatalf("got %v, want rate_limited with the wait", err)
		}
	})
}

func TestKnowledgeAnswerWithNoStructuredContentIsADecodeError(t *testing.T) {
	bodies := map[string]string{
		"missing":     `{"jsonrpc":"2.0","id":1,"result":{"content":[{"type":"text","text":"{}"}]}}`,
		"null":        `{"jsonrpc":"2.0","id":1,"result":{"content":[{"type":"text","text":"{}"}],"structuredContent":null}}`,
		"a string":    `{"jsonrpc":"2.0","id":1,"result":{"content":[{"type":"text","text":"{}"}],"structuredContent":"kayak"}}`,
		"an array":    `{"jsonrpc":"2.0","id":1,"result":{"content":[{"type":"text","text":"{}"}],"structuredContent":[1,2]}}`,
		"wrong field": `{"jsonrpc":"2.0","id":1,"result":{"content":[{"type":"text","text":"{}"}],"structuredContent":{"results":"none","passages":7}}}`,
	}
	for name, body := range bodies {
		for _, tool := range []string{plexon.KnowledgeSearchTool, plexon.KnowledgeReadTool} {
			t.Run(name+"/"+tool, func(t *testing.T) { checkDecodeError(t, tool, body) })
		}
	}
}

func checkDecodeError(t *testing.T, tool, body string) {
	t.Helper()
	c, fs := newClient(t, companyKey)
	fs.On("POST /api/v1/mcp", fakeserver.JSON(200, body))
	acct := c.Account("a")
	var err error
	if tool == plexon.KnowledgeSearchTool {
		_, err = acct.KnowledgeSearch(context.Background(), plexon.KnowledgeSearchRequest{Query: "kayak"})
	} else {
		_, err = acct.KnowledgeRead(context.Background(), plexon.KnowledgeReadRequest{})
	}
	if err == nil || !strings.Contains(err.Error(), tool) {
		t.Fatalf("got %v, want a decode error that names %s", err, tool)
	}
	var te *plexon.ToolError
	var pe *plexon.Error
	if errors.As(err, &te) || errors.As(err, &pe) {
		t.Errorf("got %#v, want neither a ToolError nor an *Error", err)
	}
}
