package plexon_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/hellenic-development/plexon-go"
	"github.com/hellenic-development/plexon-go/internal/fakeserver"
)

const companyJSON = `{"company_id": "00000000-0000-4000-8000-00000000c0de", "enabled": true,
 "balance": {"credits": 230000, "usd": 2300, "uc": 230000000000},
 "pool": {"credits": 19999, "usd": 199.99, "uc": 19999574720},
 "start": {"credits": 0, "usd": 0, "uc": 0}, "users": 1, "credits_per_usd": 100}`

func TestUSDWritesDollarsWithTwoDecimals(t *testing.T) {
	for in, want := range map[plexon.USD]string{
		plexon.Dollars(10):  "10.00",
		plexon.Cents(1050):  "10.50",
		plexon.Cents(5):     "0.05",
		plexon.Cents(0):     "0.00",
		plexon.Cents(1999):  "19.99",
		plexon.Cents(-250):  "-2.50",
		plexon.Dollars(1e6): "1000000.00",
	} {
		b, err := json.Marshal(map[string]any{"amount_usd": in})
		if err != nil {
			t.Fatal(err)
		}
		if got := string(b); got != `{"amount_usd":`+want+`}` {
			t.Errorf("%d cents: got %s, want %s", int64(in), got, want)
		}
	}
	// 19.99 is not exact as a float: reading it back must not lose a cent.
	var u plexon.USD
	if err := json.Unmarshal([]byte("19.99"), &u); err != nil || u != plexon.Cents(1999) {
		t.Errorf("read 19.99 as %d cents (%v)", int64(u), err)
	}
}

func TestCompanyAndSettings(t *testing.T) {
	c, fs := newClient(t, companyKey)
	fs.On("GET /auth/company/payg", fakeserver.JSON(200, companyJSON))
	fs.On("PUT /auth/company/payg/settings", fakeserver.JSON(200, companyJSON))

	co, err := c.Company(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if co.Balance.Credits != 230000 || co.Pool.Microcredits != 19999574720 || !*co.Enabled || *co.Users != 1 || co.CreditsPerUSD != 100 || co.AutoTopUp != nil {
		t.Errorf("company = %+v", co)
	}
	if h := fs.Last().Header; h.Get("X-Plexon-Handle") != "" {
		t.Error("a money route carried a handle")
	}
	if _, err := c.SetStartAmount(context.Background(), plexon.Dollars(10)); err != nil {
		t.Fatal(err)
	}
	if got := string(fs.Last().Body); got != `{"start_usd":10.00}` {
		t.Errorf("body = %s", got)
	}
}

func TestCompanyReadsTheAutoTopUpRule(t *testing.T) {
	c, fs := newClient(t, companyKey)
	fs.On("GET /auth/company/payg", fakeserver.JSON(200, `{"company_id":"c","balance":{"credits":1,"usd":0.01,"uc":1000000},"pool":{"credits":0,"usd":0,"uc":0},"credits_per_usd":100,
		"auto_topup":{"enabled":true,"threshold_usd":20,"amount_usd":100,"monthly_cap_usd":500,"charged_this_month_usd":100,"card":null,"paused":"card_declined","paused_at":"2026-11-28T10:00:00Z","cap_reached":false,"pending":false}}`))
	co, err := c.Company(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	// The reduced shape: no enabled, start or users.
	if co.Enabled != nil || co.Start != nil || co.Users != nil {
		t.Errorf("absent fields were filled: %+v", co)
	}
	a := co.AutoTopUp
	if a == nil || a.Card != nil || a.Paused != "card_declined" || a.PausedAt == nil || a.AmountUSD != 100 {
		t.Errorf("auto top up = %+v", a)
	}
}

func TestMovesSendTheIdempotencyKey(t *testing.T) {
	c, fs := newClient(t, companyKey)
	fs.On("POST /auth/company/payg/pool/topup",
		fakeserver.JSON(200, companyJSON),
		fakeserver.JSON(200, `{"company_id":"c","balance":{"credits":1,"usd":0.01,"uc":1000000},"pool":{"credits":0,"usd":0,"uc":0},"credits_per_usd":100,"replayed":true}`),
		fakeserver.Error(402, "company_balance_insufficient", "The reserve cannot cover the move."),
		fakeserver.Error(409, "idempotency_key_reused", "The key was used for a different move."))
	ctx := context.Background()

	first, err := c.TopUpPool(ctx, plexon.Cents(2050), plexon.WithNote("Opening pool"), plexon.WithIdempotencyKey("move-1"))
	if err != nil || first.Replayed {
		t.Fatalf("first = %+v err = %v", first, err)
	}
	req := fs.Last()
	if req.Header.Get("Idempotency-Key") != "move-1" || string(req.Body) != `{"amount_usd":20.50,"note":"Opening pool"}` {
		t.Errorf("key %q body %s", req.Header.Get("Idempotency-Key"), req.Body)
	}
	second, err := c.TopUpPool(ctx, plexon.Cents(2050), plexon.WithIdempotencyKey("move-1"))
	if err != nil || !second.Replayed {
		t.Fatalf("second = %+v err = %v", second, err)
	}
	if _, err := c.TopUpPool(ctx, plexon.Dollars(1)); !errors.Is(err, plexon.ErrReserveTooLow) {
		t.Errorf("err = %v", err)
	}
	if fs.Last().Header.Get("Idempotency-Key") != "" {
		t.Error("a key was sent that nobody gave")
	}
	if _, err := c.TopUpPool(ctx, plexon.Dollars(2), plexon.WithIdempotencyKey("move-1")); !errors.Is(err, plexon.ErrIdempotencyReused) {
		t.Errorf("err = %v", err)
	}
}

func TestAccountTopUps(t *testing.T) {
	c, fs := newClient(t, companyKey)
	fs.On("POST /auth/company/payg/users/u-2/topup", fakeserver.JSON(200, `{"user_id": "u-2", "balance": {"credits": 3499, "usd": 34.99, "uc": 3499952000}, "company": `+companyJSON+`}`))
	fs.On("POST /auth/company/payg/users/topup-all", fakeserver.JSON(200, `{"users": 2, "total": {"credits": 1000, "usd": 10, "uc": 1000000000}, "company": `+companyJSON+`, "replayed": true}`))

	one, err := c.TopUpAccount(context.Background(), "u-2", plexon.Dollars(5), plexon.WithNote("Monthly allowance"))
	if err != nil || one.UserID != "u-2" || one.Balance.Credits != 3499 || one.Company.Pool.Credits != 19999 {
		t.Fatalf("one = %+v err = %v", one, err)
	}
	all, err := c.TopUpAll(context.Background(), plexon.Dollars(5))
	if err != nil || all.Users != 2 || all.Total.Credits != 1000 || !all.Replayed {
		t.Fatalf("all = %+v err = %v", all, err)
	}
}

func TestLedgerPagesByTheLastID(t *testing.T) {
	c, fs := newClient(t, companyKey)
	page := func(from, n int) http.HandlerFunc {
		entries := make([]map[string]any, 0, n)
		for i := range n {
			entries = append(entries, map[string]any{"id": from - i, "kind": "to_pool", "amount": map[string]any{"credits": 1, "usd": 0.01, "uc": 1000000}, "actor": "key:k", "created_at": "2026-11-28T10:00:00Z"})
		}
		b, _ := json.Marshal(map[string]any{"entries": entries})
		return fakeserver.JSON(200, string(b))
	}
	fs.On("GET /auth/company/payg/ledger", page(1000, 200), page(800, 200), page(600, 7))

	var ids []int64
	for e, err := range c.Ledger(context.Background()) {
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, e.ID)
	}
	if len(ids) != 407 || ids[0] != 1000 || ids[406] != 594 {
		t.Errorf("read %d entries, first %d, last %d", len(ids), ids[0], ids[len(ids)-1])
	}
	reqs := fs.Requests()
	if len(reqs) != 3 || reqs[0].Query != "limit=200" || reqs[1].Query != "before=801&limit=200" || reqs[2].Query != "before=601&limit=200" {
		t.Errorf("queries = %q %q %q", reqs[0].Query, reqs[1].Query, reqs[2].Query)
	}
}

func TestHistoryPagesByCursor(t *testing.T) {
	c, fs := newClient(t, companyKey)
	entry := func(id int) string {
		return fmt.Sprintf(`{"id": %d, "user_id": "u", "user_email": "", "amount": {"credits": 0, "usd": 0, "uc": 425280}, "task": "text", "customer": "order+77", "group_id": "", "created_at": "2026-11-28T10:00:00Z"}`, id)
	}
	fs.On("GET /auth/company/payg/pool-usage",
		fakeserver.JSON(200, `{"entries": [`+entry(3)+`,`+entry(2)+`], "next_cursor": "MTc2NA"}`),
		fakeserver.JSON(200, `{"entries": [`+entry(1)+`], "next_cursor": ""}`))

	from := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	var ids []int64
	for e, err := range c.PoolUsage(context.Background(), plexon.PoolUsageQuery{HistoryQuery: plexon.HistoryQuery{Limit: 2, From: from, Customer: "order+77"}}) {
		if err != nil {
			t.Fatal(err)
		}
		if e.Amount.Microcredits != 425280 || e.Task != "text" {
			t.Errorf("entry = %+v", e)
		}
		ids = append(ids, e.ID)
	}
	if fmt.Sprint(ids) != "[3 2 1]" {
		t.Errorf("ids = %v", ids)
	}
	reqs := fs.Requests()
	if len(reqs) != 2 {
		t.Fatalf("%d requests", len(reqs))
	}
	if want := "customer=order%2B77&from=2026-11-01T00%3A00%3A00Z&limit=2"; reqs[0].Query != want {
		t.Errorf("first query = %s", reqs[0].Query)
	}
	if want := "cursor=MTc2NA&customer=order%2B77&from=2026-11-01T00%3A00%3A00Z&limit=2"; reqs[1].Query != want {
		t.Errorf("second query = %s", reqs[1].Query)
	}
}

func TestHistoryStopsOnARepeatedCursor(t *testing.T) {
	c, fs := newClient(t, companyKey)
	fs.On("GET /auth/company/payg/pool-usage", fakeserver.JSON(200, `{"entries": [], "next_cursor": "same"}`))
	var last error
	n := 0
	for _, err := range c.PoolUsage(context.Background(), plexon.PoolUsageQuery{}) {
		last = err
		if n++; n > 5 {
			t.Fatal("the loop did not stop")
		}
	}
	if last == nil || len(fs.Requests()) != 2 {
		t.Errorf("err = %v after %d requests", last, len(fs.Requests()))
	}
}

func TestAccountsPageByOffset(t *testing.T) {
	c, fs := newClient(t, companyKey)
	user := func(h string) string {
		return `{"id": "id-` + h + `", "email": "", "firstname": "", "lastname": "", "handle": "` + h + `", "payg_since": null, "balance": {"credits": 0, "usd": 0, "uc": 0}}`
	}
	fs.On("GET /auth/company/payg/users",
		fakeserver.JSON(200, `{"users": [`+user("a")+`,`+user("b")+`], "total": 3}`),
		fakeserver.JSON(200, `{"users": [`+user("c")+`], "total": 3}`),
		fakeserver.JSON(200, `{"users": [`+user("cust+1")+`], "total": 1}`),
		fakeserver.JSON(200, `{"users": [], "total": 0}`))

	var handles []string
	for u, err := range c.Accounts(context.Background(), plexon.AccountsQuery{Limit: 2, Search: "x"}) {
		if err != nil {
			t.Fatal(err)
		}
		if u.PaygSince != nil || u.Balance == nil {
			t.Errorf("user = %+v", u)
		}
		handles = append(handles, u.Handle)
	}
	if fmt.Sprint(handles) != "[a b c]" {
		t.Errorf("handles = %v", handles)
	}
	if reqs := fs.Requests(); reqs[0].Query != "limit=2&search=x" || reqs[1].Query != "limit=2&offset=2&search=x" {
		t.Errorf("queries = %q %q", reqs[0].Query, reqs[1].Query)
	}

	found, err := c.FindAccount(context.Background(), "cust+1")
	if err != nil || found.ID != "id-cust+1" {
		t.Fatalf("found = %+v err = %v", found, err)
	}
	if q := fs.Last().Query; q != "handle=cust%2B1&limit=1" {
		t.Errorf("a plus sign must travel as %%2B: %s", q)
	}
	if _, err := c.FindAccount(context.Background(), "nobody"); !errors.Is(err, plexon.ErrAccountNotFound) {
		t.Errorf("err = %v", err)
	}
}

func TestCreateAccountAndKeys(t *testing.T) {
	c, fs := newClient(t, companyKey)
	fs.On("POST /auth/company/payg/users", fakeserver.JSON(201, `{"user": {"id": "u-2", "email": "maria@example.com", "firstname": "Maria", "lastname": "Papadopoulou", "handle": "cust-5107", "payg_since": "2026-11-28T10:00:00Z"},
		"start": {"credits": 1000, "usd": 10, "uc": 1000000000},
		"access_key": {"id": "k-2", "prefix": "plx_u_Ab12Cd", "token": "plx_u_secret"}}`))
	fs.On("GET /auth/company/payg/users/u-2", fakeserver.JSON(200, `{"user": {"id": "u-2", "email": "maria@example.com", "handle": "cust-5107", "payg_since": "2026-11-28T10:00:00Z"}, "balance": {"credits": 1000, "usd": 10, "uc": 1000000000},
		"ledger": [{"id": 90377, "kind": "debit", "amount": {"credits": 0, "usd": 0, "uc": 425280}, "pool": {"credits": 0, "usd": 0, "uc": 425280}, "task": "text", "note": "", "customer": "", "group_id": "", "created_at": "2026-11-28T10:00:00Z"}],
		"next_cursor": ""}`))
	fs.On("GET /auth/company/payg/users/u-2/keys", fakeserver.JSON(200, `{"keys": [{"id": "k-2", "kind": "user", "name": "", "prefix": "plx_u_Ab12Cd", "created_at": "2026-11-28T10:00:00Z", "created_by": "key:k", "last_used_at": null, "revoked_at": "2026-11-28T11:00:00Z"}]}`))
	fs.On("POST /auth/company/payg/users/u-2/keys", fakeserver.JSON(201, `{"id": "k-3", "prefix": "plx_u_Xy98Zw", "token": "plx_u_other"}`))
	fs.On("DELETE /auth/company/payg/users/u-2/keys/k-3", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) })
	ctx := context.Background()

	start := plexon.Dollars(10)
	created, err := c.CreateAccount(ctx, plexon.NewAccount{Email: "maria@example.com", Handle: "cust-5107", Firstname: "Maria", Start: &start, IssueKey: true})
	if err != nil {
		t.Fatal(err)
	}
	if created.User.ID != "u-2" || created.Start.Credits != 1000 || created.AccessKey.Token != "plx_u_secret" || created.User.PaygSince == nil {
		t.Errorf("created = %+v", created)
	}
	if got := string(fs.Last().Body); got != `{"email":"maria@example.com","handle":"cust-5107","firstname":"Maria","start_usd":10.00,"issue_key":true}` {
		t.Errorf("body = %s", got)
	}

	var kinds []string
	for m, err := range c.AccountHistory(ctx, "u-2", plexon.HistoryQuery{}) {
		if err != nil {
			t.Fatal(err)
		}
		kinds = append(kinds, m.Kind)
		if m.Pool.Microcredits != 425280 {
			t.Errorf("movement = %+v", m)
		}
	}
	if fmt.Sprint(kinds) != "[debit]" {
		t.Errorf("kinds = %v", kinds)
	}

	keys, err := c.UserKeys(ctx, "u-2")
	if err != nil || len(keys) != 1 || keys[0].LastUsedAt != nil || keys[0].RevokedAt == nil {
		t.Fatalf("keys = %+v err = %v", keys, err)
	}
	key, err := c.CreateUserKey(ctx, "u-2", "laptop")
	if err != nil || key.Token != "plx_u_other" {
		t.Fatalf("key = %+v err = %v", key, err)
	}
	if got := string(fs.Last().Body); got != `{"name":"laptop"}` {
		t.Errorf("body = %s", got)
	}
	if err := c.RevokeUserKey(ctx, "u-2", "k-3"); err != nil {
		t.Fatal(err)
	}
}

func TestOwnLedgerWithAUserKey(t *testing.T) {
	c, fs := newClient(t, userKey)
	fs.On("GET /auth/billing/payg/ledger", fakeserver.JSON(200, `{"ledger": [{"id": 90433, "kind": "company", "amount": {"credits": 500, "usd": 5, "uc": 500000000}, "pool": {"credits": 0, "usd": 0, "uc": 0}, "task": "", "note": "Company top-up: Monthly allowance", "customer": "", "group_id": "", "created_at": "2026-11-28T10:00:00Z"}], "next_cursor": ""}`))
	rows, next, err := c.Self().HistoryPage(context.Background(), plexon.HistoryQuery{Limit: 10})
	if err != nil || next != "" || len(rows) != 1 || rows[0].Kind != "company" || rows[0].Amount.Credits != 500 {
		t.Fatalf("rows = %+v next = %q err = %v", rows, next, err)
	}
}

func TestHostedTools(t *testing.T) {
	c, fs := newClient(t, companyKey)
	fs.On("POST /api/v1/mcp",
		fakeserver.JSON(200, `{"jsonrpc":"2.0","id":1,"result":{"ttlMs":3600000,"cacheScope":"public","tools":[{"name":"plexon_nutrition","description":"Looks up foods.","inputSchema":{"type":"object"},"outputSchema":{"type":"object"}}]}}`),
		fakeserver.JSON(200, `{"jsonrpc":"2.0","id":2,"result":{"content":[{"type":"text","text":"send at most 32 items in one call; split a longer list"}],"isError":true}}`),
		fakeserver.JSON(200, `{"jsonrpc":"2.0","id":3,"error":{"code":-32603,"message":"the tool failed"}}`),
		fakeserver.JSON(400, `{"jsonrpc":"2.0","id":4,"error":{"code":-32602,"message":"unknown tool"}}`),
		fakeserver.Error(429, "rate_limited", "Too many calls.", "Retry-After: 1"))
	acct := c.Account("cust-4821")
	ctx := context.Background()

	for range 2 { // the second read comes from the client's cache
		tools, err := acct.HostedTools(ctx)
		if err != nil || len(tools) != 1 || tools[0].Tool().Name != "plexon_nutrition" {
			t.Fatalf("tools = %+v err = %v", tools, err)
		}
	}
	if n := len(fs.Requests()); n != 1 {
		t.Fatalf("the list was fetched %d times", n)
	}
	list := fs.Last()
	if list.Header.Get("Mcp-Method") != "tools/list" || list.Header.Get("MCP-Protocol-Version") != "2026-07-28" || list.Header.Get("Mcp-Name") != "" || list.Header.Get("X-Plexon-Handle") != "cust-4821" {
		t.Errorf("list headers = %v", list.Header)
	}

	call := plexon.ToolCall{ID: "call_1", Type: "function", Function: plexon.FunctionCall{Name: "plexon_nutrition", Arguments: `{"items":[{"name":"feta","grams":50}]}`}}
	msg, err := acct.RunToolCall(ctx, call)
	if err != nil {
		t.Fatal(err)
	}
	if msg.Role != plexon.RoleTool || msg.ToolCallID != "call_1" || msg.Name != "plexon_nutrition" || msg.Content.Text != "send at most 32 items in one call; split a longer list" {
		t.Errorf("message = %+v", msg)
	}
	sent := fs.Last()
	if sent.Header.Get("Mcp-Method") != "tools/call" || sent.Header.Get("Mcp-Name") != "plexon_nutrition" {
		t.Errorf("call headers = %v", sent.Header)
	}
	params := sent.JSON(t)["params"].(map[string]any)
	if params["name"] != "plexon_nutrition" || params["arguments"].(map[string]any)["items"] == nil || params["_meta"].(map[string]any)["io.modelcontextprotocol/protocolVersion"] != "2026-07-28" {
		t.Errorf("params = %v", params)
	}

	var pe *plexon.Error
	if _, err := acct.CallHostedTool(ctx, "plexon_nutrition", nil); !errors.As(err, &pe) || pe.RPCCode != -32603 || pe.Status != 200 {
		t.Errorf("a failed tool: %v", err)
	}
	if _, err := acct.CallHostedTool(ctx, "nope", nil); !errors.As(err, &pe) || pe.RPCCode != -32602 || pe.Status != 400 || pe.Message != "unknown tool" {
		t.Errorf("a protocol error: %#v", err)
	}
	if _, err := acct.CallHostedTool(ctx, "plexon_nutrition", nil); !errors.Is(err, plexon.ErrRateLimited) || !errors.As(err, &pe) || pe.RetryAfter != time.Second {
		t.Errorf("a rate limit: %v", err)
	}
}
