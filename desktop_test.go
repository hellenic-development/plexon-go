package plexon_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/hellenic-development/plexon-go"
	"github.com/hellenic-development/plexon-go/internal/fakeserver"
)

// The answers below are the server's own, from the routes' test rig (100
// credits to the dollar), with whole ids in place of the ones it made.
const (
	groupA = "31f0fe02-0000-4000-8000-00000000000a"
	groupB = "270b436c-0000-4000-8000-00000000000b"

	desktopViewJSON = `{"enabled":true,"monthly_share":{"credits":50,"usd":0.5,"uc":50000000},"member_amount":null,"resets_at":"2026-12-01T00:00:00Z",
 "desktop_this_month":{"credits":7,"usd":0.07,"uc":7000000},"software_this_month":{"credits":5,"usd":0.05,"uc":5000000},"share_left":{"credits":43,"usd":0.43,"uc":43000000},
 "groups":[{"group_id":"` + groupA + `","slug":"desk-views-a","name":"Front desk","amount":{"credits":30,"usd":0.3,"uc":30000000},"members":1,"spent":{"credits":4,"usd":0.04,"uc":4000000}},
  {"group_id":"` + groupB + `","slug":"desk-views-b","name":"Night shift","amount":null,"members":2,"spent":{"credits":0,"usd":0,"uc":0}}],
 "no_group":{"members":1,"spent":{"credits":3,"usd":0.03,"uc":3000000}}}`

	desktopSavedJSON = `{"enabled":true,"monthly_share":{"credits":100000000,"usd":1000000,"uc":100000000000000},"member_amount":{"credits":250,"usd":2.5,"uc":250000000},"resets_at":"2026-12-01T00:00:00Z",
 "desktop_this_month":{"credits":0,"usd":0,"uc":0},"software_this_month":{"credits":0,"usd":0,"uc":0},"share_left":{"credits":100000000,"usd":1000000,"uc":100000000000000},
 "groups":[{"group_id":"538c9a57-0000-4000-8000-000000000001","slug":"desk-api-staff","name":"desk-api-staff","amount":null,"members":0,"spent":{"credits":0,"usd":0,"uc":0}}],
 "no_group":{"members":0,"spent":{"credits":0,"usd":0,"uc":0}}}`

	desktopGroupJSON = `{"group_id":"4c791c41-0000-4000-8000-000000000002","slug":"desk-api-staff","name":"desk-api-staff","amount":{"credits":2000,"usd":20,"uc":2000000000},"members":0,"spent":{"credits":0,"usd":0,"uc":0}}`
)

// desktopMember is one row of the members list. With from "none" the person
// has no amount, as the server writes it: amount null, no amount_group_id.
func desktopMember(id, from string) string {
	amount, groupID := `{"credits":30,"usd":0.3,"uc":30000000}`, groupA
	if from == "none" {
		amount, groupID = "null", ""
	}
	return `{"user_id":"` + id + `","email":"m1@views.test","firstname":"Ada","lastname":"Byron","handle":"ada.b","groups":[{"group_id":"` + groupA + `","slug":"desk-views-a","name":"Front desk"},{"group_id":"` + groupB + `","slug":"desk-views-b","name":"Night shift"}],
 "amount":` + amount + `,"amount_from":"` + from + `","amount_group_id":"` + groupID + `","drawn":{"credits":4,"usd":0.04,"uc":4000000},"left":{"credits":26,"usd":0.26,"uc":26000000}}`
}

func TestDesktopAccessReadsTheSettingsAndTheMonth(t *testing.T) {
	c, fs := newClient(t, companyKey)
	fs.On("GET /auth/company/payg/desktop", fakeserver.JSON(200, desktopViewJSON),
		fakeserver.JSON(200, `{"enabled":false,"monthly_share":{"credits":0,"usd":0,"uc":0},"member_amount":null,"share_left":{"credits":0,"usd":0,"uc":0},"groups":[],"no_group":{"members":0,"spent":{"credits":0,"usd":0,"uc":0}}}`))

	d, err := c.DesktopAccess(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if r := fs.Last(); r.Method != http.MethodGet || r.Path != "/auth/company/payg/desktop" || len(r.Body) != 0 {
		t.Errorf("request = %s %s %s", r.Method, r.Path, r.Body)
	}
	if !d.Enabled || d.MonthlyShare == nil || d.MonthlyShare.Credits != 50 || d.MemberAmount != nil {
		t.Errorf("settings = %+v share %+v member %+v", d, d.MonthlyShare, d.MemberAmount)
	}
	if !d.ResetsAt.Equal(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)) || d.DesktopThisMonth.Microcredits != 7000000 || d.SoftwareThisMonth.Credits != 5 {
		t.Errorf("month = %v %+v %+v", d.ResetsAt, d.DesktopThisMonth, d.SoftwareThisMonth)
	}
	if d.ShareLeft == nil || d.ShareLeft.Credits != 43 {
		t.Errorf("share left = %+v", d.ShareLeft)
	}
	if len(d.Groups) != 2 {
		t.Fatalf("groups = %+v", d.Groups)
	}
	if g := d.Groups[0]; g.GroupID != groupA || g.Slug != "desk-views-a" || g.Name != "Front desk" || g.Amount == nil || g.Amount.Credits != 30 || g.Members != 1 || g.Spent.Credits != 4 {
		t.Errorf("group a = %+v", g)
	}
	if g := d.Groups[1]; g.Name != "Night shift" || g.Amount != nil || g.Members != 2 {
		t.Errorf("a group with no amount = %+v", g)
	}
	if d.NoGroup.Members != 1 || d.NoGroup.Spent.Credits != 3 {
		t.Errorf("no group = %+v", d.NoGroup)
	}

	// An amount of 0 is a real amount, told apart from one that is not set,
	// and a share of 0 leaves 0, not nil.
	if d, err = c.DesktopAccess(context.Background()); err != nil {
		t.Fatal(err)
	}
	if d.MonthlyShare == nil || d.MonthlyShare.Microcredits != 0 || d.ShareLeft == nil || d.ShareLeft.Microcredits != 0 {
		t.Errorf("a share of 0 = %+v share left %+v", d, d.ShareLeft)
	}
}

func TestSetDesktopAccessSendsOnlyWhatItChanges(t *testing.T) {
	c, fs := newClient(t, companyKey)
	ctx := context.Background()
	cases := []struct {
		name string
		opts []plexon.DesktopChange
		want string
	}{
		{"nothing", nil, `{}`},
		{"every field", []plexon.DesktopChange{plexon.WithDesktopEnabled(true), plexon.WithMonthlyShare(plexon.Dollars(1_000_000)), plexon.WithMemberAmount(plexon.Cents(250))},
			`{"enabled":true,"member_amount_usd":2.50,"monthly_share_usd":1000000.00}`},
		{"the switch off", []plexon.DesktopChange{plexon.WithDesktopEnabled(false)}, `{"enabled":false}`},
		{"an amount of 0", []plexon.DesktopChange{plexon.WithMemberAmount(plexon.Cents(0))}, `{"member_amount_usd":0.00}`},
		{"both emptied", []plexon.DesktopChange{plexon.WithoutMonthlyShare(), plexon.WithoutMemberAmount()}, `{"member_amount_usd":null,"monthly_share_usd":null}`},
		{"the last word wins", []plexon.DesktopChange{plexon.WithMonthlyShare(plexon.Dollars(5)), plexon.WithoutMonthlyShare()}, `{"monthly_share_usd":null}`},
		{"set after empty", []plexon.DesktopChange{plexon.WithoutMemberAmount(), plexon.WithMemberAmount(plexon.Dollars(3))}, `{"member_amount_usd":3.00}`},
	}
	for range cases {
		fs.On("PUT /auth/company/payg/desktop", fakeserver.JSON(200, desktopSavedJSON))
	}
	fs.On("PUT /auth/company/payg/desktop", fakeserver.Error(400, "invalid_amount", "An amount is at most $1,000,000."))

	for _, tc := range cases {
		d, err := c.SetDesktopAccess(ctx, tc.opts...)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		r := fs.Last()
		if r.Method != http.MethodPut || r.Path != "/auth/company/payg/desktop" || string(r.Body) != tc.want {
			t.Errorf("%s: sent %s %s %s, want %s", tc.name, r.Method, r.Path, r.Body, tc.want)
		}
		if !d.Enabled || d.MonthlyShare.USD != 1_000_000 || d.MemberAmount.Microcredits != 250000000 || len(d.Groups) != 1 || d.Groups[0].Amount != nil {
			t.Errorf("%s: answer = %+v", tc.name, d)
		}
	}

	var pe *plexon.Error
	if _, err := c.SetDesktopAccess(ctx, plexon.WithMonthlyShare(plexon.Cents(100_000_001))); !errors.As(err, &pe) || pe.Status != 400 || pe.Key != plexon.KeyInvalidAmount {
		t.Errorf("a refused amount: %v", err)
	}
	if got := string(fs.Last().Body); got != `{"monthly_share_usd":1000000.01}` {
		t.Errorf("the refused amount sent %s", got)
	}
}

func TestSetGroupAmountSetsAndEmpties(t *testing.T) {
	c, fs := newClient(t, companyKey)
	const id = "4c791c41-0000-4000-8000-000000000002"
	fs.On("PUT /auth/company/payg/desktop/groups/"+id, fakeserver.JSON(200, desktopGroupJSON))
	ctx := context.Background()

	g, err := c.SetGroupAmount(ctx, id, plexon.Dollars(20))
	if err != nil {
		t.Fatal(err)
	}
	if got := string(fs.Last().Body); got != `{"amount_usd":20.00}` || fs.Last().Method != http.MethodPut {
		t.Errorf("set sent %s %s", fs.Last().Method, got)
	}
	if g.GroupID != id || g.Amount == nil || g.Amount.Credits != 2000 || g.Members != 0 {
		t.Errorf("group = %+v", g)
	}
	if _, err := c.SetGroupAmount(ctx, id, plexon.Cents(0)); err != nil || string(fs.Last().Body) != `{"amount_usd":0.00}` {
		t.Errorf("an amount of 0 sent %s (%v)", fs.Last().Body, err)
	}
	if _, err := c.ClearGroupAmount(ctx, id); err != nil || string(fs.Last().Body) != `{"amount_usd":null}` {
		t.Errorf("an emptied amount sent %s (%v)", fs.Last().Body, err)
	}

	fs.On("PUT /auth/company/payg/desktop/groups/nobody", fakeserver.Error(404, "group_not_found", "Your company has no user group with this id."))
	if _, err := c.SetGroupAmount(ctx, "nobody", plexon.Dollars(1)); !errors.Is(err, plexon.ErrGroupNotFound) {
		t.Errorf("an unknown group: %v", err)
	}
	if _, err := c.ClearGroupAmount(ctx, "nobody"); !errors.Is(err, plexon.ErrGroupNotFound) {
		t.Errorf("an unknown group: %v", err)
	}
	n := len(fs.Requests())
	if _, err := c.SetGroupAmount(ctx, "", plexon.Dollars(1)); err == nil || len(fs.Requests()) != n {
		t.Errorf("an empty group id was sent: %v", err)
	}
}

func TestDesktopMembersPageByOffset(t *testing.T) {
	c, fs := newClient(t, companyKey)
	fs.On("GET /auth/company/payg/desktop/members",
		fakeserver.JSON(200, `{"members":[`+desktopMember("m1", "group")+`,`+desktopMember("m2", "company")+`],"total":3}`),
		fakeserver.JSON(200, `{"members":[`+desktopMember("m3", "none")+`],"total":3}`),
		fakeserver.JSON(200, `{"members":[],"total":0}`))

	var ids, from []string
	for m, err := range c.DesktopMembers(context.Background(), plexon.DesktopMembersQuery{GroupID: groupA, Limit: 2}) {
		if err != nil {
			t.Fatal(err)
		}
		ids, from = append(ids, m.UserID), append(from, string(m.AmountFrom))
		if m.Email != "m1@views.test" || m.Firstname != "Ada" || m.Lastname != "Byron" || m.Handle != "ada.b" || len(m.Groups) != 2 ||
			m.Groups[0].Name != "Front desk" || m.Groups[1].Slug != "desk-views-b" || m.Groups[1].Name != "Night shift" ||
			m.Drawn.Credits != 4 || m.Left.Microcredits != 26000000 {
			t.Errorf("member = %+v", m)
		}
		if m.AmountFrom == plexon.AmountFromNone {
			if m.Amount != nil || m.AmountGroupID != "" {
				t.Errorf("a member with no amount = %+v", m)
			}
		} else if m.Amount == nil || m.Amount.Credits != 30 || m.AmountGroupID != groupA {
			t.Errorf("a member's amount = %+v", m)
		}
	}
	if fmt.Sprint(ids) != "[m1 m2 m3]" || fmt.Sprint(from) != "[group company none]" {
		t.Errorf("ids = %v, from = %v", ids, from)
	}
	reqs := fs.Requests()
	if len(reqs) != 2 || reqs[0].Query != "group_id="+groupA+"&limit=2" || reqs[1].Query != "group_id="+groupA+"&limit=2&offset=2" {
		t.Errorf("queries = %v", reqs)
	}

	rows, total, err := c.DesktopMembersPage(context.Background(), plexon.DesktopMembersQuery{})
	if err != nil || len(rows) != 0 || total != 0 || fs.Last().Query != "" {
		t.Errorf("an empty page: %v %d %v, query %q", rows, total, err, fs.Last().Query)
	}

	// An empty page ends the loop even when total says more are left (a
	// person left the company between two pages), and with no Limit the
	// iterator asks for pages of 500.
	// The second answer is there only to end a loop that asked again.
	c, fs = newClient(t, companyKey)
	fs.On("GET /auth/company/payg/desktop/members", fakeserver.JSON(200, `{"members":[],"total":7}`),
		fakeserver.JSON(200, `{"members":[`+desktopMember("m4", "none")+`],"total":4}`))
	for m, err := range c.DesktopMembers(context.Background(), plexon.DesktopMembersQuery{Offset: 3}) {
		t.Errorf("an empty page yielded %s (%v)", m.UserID, err)
	}
	if reqs := fs.Requests(); len(reqs) != 1 || reqs[0].Query != "limit=500&offset=3" {
		t.Errorf("an empty page with more left: %v", reqs)
	}
	if plexon.AmountFromGroup != "group" || plexon.AmountFromCompany != "company" || plexon.AmountFromNone != "none" {
		t.Error("the amount_from values moved")
	}
}

func TestPoolUsageFiltersByUse(t *testing.T) {
	c, fs := newClient(t, companyKey)
	entry := func(id int, desktop bool) string {
		return fmt.Sprintf(`{"id": %d, "user_id": "u", "user_email": "", "amount": {"credits": 1, "usd": 0.01, "uc": 1419360}, "task": "text", "customer": "", "group_id": "", "desktop": %t, "created_at": "2026-11-30T10:00:00Z"}`, id, desktop)
	}
	fs.On("GET /auth/company/payg/pool-usage",
		fakeserver.JSON(200, `{"entries": [`+entry(3, true)+`], "next_cursor": "Mg"}`),
		fakeserver.JSON(200, `{"entries": [`+entry(2, true)+`], "next_cursor": ""}`),
		fakeserver.JSON(200, `{"entries": [`+entry(1, false)+`], "next_cursor": ""}`),
		fakeserver.JSON(200, `{"entries": [`+entry(1, false)+`,`+entry(2, true)+`], "next_cursor": ""}`))
	ctx := context.Background()

	var desktop []bool
	for e, err := range c.PoolUsage(ctx, plexon.PoolUsageQuery{HistoryQuery: plexon.HistoryQuery{Limit: 1}, Use: plexon.PoolUseDesktop}) {
		if err != nil {
			t.Fatal(err)
		}
		desktop = append(desktop, e.Desktop)
	}
	if fmt.Sprint(desktop) != "[true true]" {
		t.Errorf("desktop = %v", desktop)
	}
	rows, _, err := c.PoolUsagePage(ctx, plexon.PoolUsageQuery{Use: plexon.PoolUseSoftware})
	if err != nil || len(rows) != 1 || rows[0].Desktop {
		t.Errorf("software rows = %+v (%v)", rows, err)
	}
	if _, _, err := c.PoolUsagePage(ctx, plexon.PoolUsageQuery{}); err != nil {
		t.Fatal(err)
	}
	reqs := fs.Requests()
	for i, want := range []string{"desktop=true&limit=1", "cursor=Mg&desktop=true&limit=1", "desktop=false", ""} {
		if reqs[i].Query != want {
			t.Errorf("query %d = %q, want %q", i, reqs[i].Query, want)
		}
	}
	if plexon.PoolUseAll != "" {
		t.Error("the zero value must read every row")
	}
	if _, _, err := c.PoolUsagePage(ctx, plexon.PoolUsageQuery{Use: "Desktop"}); err == nil || len(fs.Requests()) != 4 {
		t.Errorf("an unknown use was sent: %v", err)
	}
}

func TestCompanyCarriesTheDesktopSummary(t *testing.T) {
	c, fs := newClient(t, companyKey)
	fs.On("GET /auth/company/payg",
		fakeserver.JSON(200, companyJSON[:len(companyJSON)-1]+`, "desktop":{"enabled":true,"desktop_this_month":{"credits":7,"usd":0.07,"uc":7000000},"software_this_month":{"credits":5,"usd":0.05,"uc":5000000}}}`),
		fakeserver.JSON(200, companyJSON))
	co, err := c.Company(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if d := co.Desktop; d == nil || !d.Enabled || d.DesktopThisMonth.Credits != 7 || d.SoftwareThisMonth.Microcredits != 5000000 {
		t.Errorf("desktop = %+v", co.Desktop)
	}
	// An older server sends no block.
	if co, err = c.Company(context.Background()); err != nil || co.Desktop != nil {
		t.Errorf("an answer with no block: %+v (%v)", co.Desktop, err)
	}
}

// The answer to a money move carries the company without the desktop block,
// as the server writes it (movedCompanyView), so Desktop is nil there.
func TestMoveAnswersCarryNoDesktopSummary(t *testing.T) {
	c, fs := newClient(t, companyKey)
	fs.On("POST /auth/company/payg/pool/topup", fakeserver.JSON(200, companyJSON))
	fs.On("POST /auth/company/payg/users/u-2/topup", fakeserver.JSON(200, `{"user_id": "u-2", "company": `+companyJSON+`}`))
	fs.On("POST /auth/company/payg/users/topup-all", fakeserver.JSON(200, `{"users": 2, "total": {"credits": 1000, "usd": 10, "uc": 1000000000}, "company": `+companyJSON+`}`))
	ctx := context.Background()

	pool, err := c.TopUpPool(ctx, plexon.Dollars(1))
	if err != nil || pool.Desktop != nil {
		t.Errorf("pool top up: desktop %+v (%v)", pool, err)
	}
	one, err := c.TopUpAccount(ctx, "u-2", plexon.Dollars(1))
	if err != nil || one.Company.Desktop != nil {
		t.Errorf("account top up: desktop %+v (%v)", one, err)
	}
	all, err := c.TopUpAll(ctx, plexon.Dollars(1))
	if err != nil || all.Company.Desktop != nil {
		t.Errorf("top up of all: desktop %+v (%v)", all, err)
	}
}

func TestDesktopCallsNeedACompanyKey(t *testing.T) {
	c, fs := newClient(t, userKey)
	ctx := context.Background()
	for name, call := range map[string]func() error{
		"read":    func() error { _, err := c.DesktopAccess(ctx); return err },
		"write":   func() error { _, err := c.SetDesktopAccess(ctx, plexon.WithDesktopEnabled(true)); return err },
		"group":   func() error { _, err := c.SetGroupAmount(ctx, "g", plexon.Dollars(1)); return err },
		"clear":   func() error { _, err := c.ClearGroupAmount(ctx, "g"); return err },
		"members": func() error { _, _, err := c.DesktopMembersPage(ctx, plexon.DesktopMembersQuery{}); return err },
		"usage": func() error {
			_, _, err := c.PoolUsagePage(ctx, plexon.PoolUsageQuery{Use: plexon.PoolUseDesktop})
			return err
		},
	} {
		if err := call(); !errors.Is(err, plexon.ErrWrongKey) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if n := len(fs.Requests()); n != 0 {
		t.Errorf("%d requests were sent", n)
	}
}

func TestCompanyLimitRefusalDecodes(t *testing.T) {
	c, fs := newClient(t, userKey)
	const member = "You have used the credits Acme set for you this month. They start again on 1 December. Ask your company admin if you need more."
	fs.On("POST /api/v1/chat",
		fakeserver.ErrorWith(402, "credits_exhausted", member, map[string]any{"company_limit": "member", "resets_at": "2026-12-01T00:00:00Z"}),
		fakeserver.ErrorWith(402, "credits_exhausted", "Acme has not turned on its credits for the desktop app. Ask your company admin.", map[string]any{"company_limit": "off"}),
		fakeserver.ErrorWith(402, "credits_exhausted", "Acme has used its credits for the desktop app this month.", map[string]any{"company_limit": "share", "resets_at": "2026-12-01T00:00:00Z", "limit": 4000}),
		fakeserver.Error(402, "credits_exhausted", "Your credits are used up."))
	ctx := context.Background()
	req := plexon.ChatRequest{Messages: []plexon.Message{plexon.UserText("Hi")}}
	december := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

	for _, want := range []struct {
		limit  plexon.CompanyLimit
		resets time.Time
		n      int
	}{
		{plexon.CompanyLimitMember, december, 0},
		{plexon.CompanyLimitOff, time.Time{}, 0},
		{plexon.CompanyLimitShare, december, 4000},
		{"", time.Time{}, 0},
	} {
		_, err := c.Self().Chat(ctx, req)
		var pe *plexon.Error
		if !errors.Is(err, plexon.ErrCreditsExhausted) || !errors.As(err, &pe) {
			t.Fatalf("err = %v", err)
		}
		if pe.CompanyLimit != want.limit || !pe.ResetsAt.Equal(want.resets) || pe.Limit != want.n || pe.Status != 402 || pe.Message == "" {
			t.Errorf("%q: got limit %q resets %v n %d status %d message %q", want.limit, pe.CompanyLimit, pe.ResetsAt, pe.Limit, pe.Status, pe.Message)
		}
	}
	if plexon.CompanyLimitMember != "member" || plexon.CompanyLimitShare != "share" || plexon.CompanyLimitOff != "off" {
		t.Error("the company_limit values moved")
	}
}
