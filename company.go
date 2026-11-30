package plexon

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

const paygPath = "/auth/company/payg"

// Company is your company's pay as you go state: the reserve Plexon funds,
// the pool your accounts draw on, and the amount a new account starts with.
type Company struct {
	CompanyID string `json:"company_id"`
	// Balance is the reserve. Money moves from it to the pool or to an
	// account, never back.
	Balance Amount `json:"balance"`
	// Pool is what every account of the company may draw on.
	Pool          Amount `json:"pool"`
	CreditsPerUSD int64  `json:"credits_per_usd"`
	// Enabled, Start and Users are nil in the rare answer to a money move
	// whose company could not be read again. The move itself happened.
	Enabled *bool `json:"enabled,omitempty"`
	// Start is what an account created through the company API starts
	// with.
	Start *Amount `json:"start,omitempty"`
	Users *int    `json:"users,omitempty"`
	// AutoTopUp is the automatic top up of the pool from a saved card,
	// when one was set up in the company panel.
	AutoTopUp *AutoTopUp `json:"auto_topup,omitempty"`
	// Desktop is the short form of [Client.DesktopAccess]. The server fills
	// it on the answers of [Client.Company] and [Client.SetStartAmount] only.
	// It is nil on the Company that a money move answers ([Client.TopUpPool],
	// [Client.TopUpAccount], [Client.TopUpAll]) and on a server that has no
	// desktop access: check it before you read it.
	Desktop *CompanyDesktop `json:"desktop,omitempty"`
}

// CompanyDesktop is the desktop access switch and this month's two sums:
// what people's own use drew from the pool, and what your software drew.
type CompanyDesktop struct {
	Enabled           bool   `json:"enabled"`
	DesktopThisMonth  Amount `json:"desktop_this_month"`
	SoftwareThisMonth Amount `json:"software_this_month"`
}

// AutoTopUp is the rule that refills the pool from a saved card. It is set in
// the company panel; a key can only read it. Its sums are whole dollars.
type AutoTopUp struct {
	Enabled             bool  `json:"enabled"`
	ThresholdUSD        int64 `json:"threshold_usd"`
	AmountUSD           int64 `json:"amount_usd"`
	MonthlyCapUSD       int64 `json:"monthly_cap_usd"`
	ChargedThisMonthUSD int64 `json:"charged_this_month_usd"`
	Card                *Card `json:"card"`
	// Paused is empty while the rule runs, or why it stopped:
	// card_declined, authentication_required, tax_location, stripe_error.
	Paused     string     `json:"paused"`
	PausedAt   *time.Time `json:"paused_at,omitempty"`
	CapReached bool       `json:"cap_reached"`
	Pending    bool       `json:"pending"`
}

// Card is the saved card of an automatic top up.
type Card struct {
	Brand    string `json:"brand"`
	Last4    string `json:"last4"`
	ExpMonth int    `json:"exp_month"`
	ExpYear  int    `json:"exp_year"`
}

// money refuses a money route with a user key before a request is sent.
func (c *Client) money() error {
	if c.kind == keyUser {
		return fmt.Errorf("%w: the company routes need a company key", ErrWrongKey)
	}
	return nil
}

// Company reads the company.
func (c *Client) Company(ctx context.Context) (*Company, error) {
	if err := c.money(); err != nil {
		return nil, err
	}
	var out Company
	if _, err := c.call(ctx, request{method: http.MethodGet, path: paygPath}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// SetStartAmount sets what a new account starts with: zero, or 1 to 5,000
// dollars.
func (c *Client) SetStartAmount(ctx context.Context, start USD) (*Company, error) {
	if err := c.money(); err != nil {
		return nil, err
	}
	var out Company
	body := map[string]any{"start_usd": start}
	if _, err := c.call(ctx, request{method: http.MethodPut, path: paygPath + "/settings", body: body}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// move is the options of a money move.
type move struct {
	note string
	key  string
}

// MoveOption is an option of a money move.
type MoveOption func(*move)

// WithNote adds a note of up to 500 characters, kept in the ledger.
func WithNote(note string) MoveOption { return func(m *move) { m.note = note } }

// WithIdempotencyKey names the move, with up to 200 characters, so that
// sending it again is safe: the same key with the same move is answered from
// the first one and moves nothing more. Use one whenever a move may be sent
// twice, such as after a timeout. The same key with a different move answers
// [ErrIdempotencyReused].
func WithIdempotencyKey(key string) MoveOption { return func(m *move) { m.key = key } }

// moveRequest builds the request of a money move.
func moveRequest(path string, amount USD, opts []MoveOption) request {
	var m move
	for _, opt := range opts {
		opt(&m)
	}
	body := map[string]any{"amount_usd": amount}
	if m.note != "" {
		body["note"] = m.note
	}
	r := request{method: http.MethodPost, path: path, body: body}
	if m.key != "" {
		r.header = http.Header{"Idempotency-Key": {m.key}}
	}
	return r
}

// PoolTopUp is the answer to filling the pool.
type PoolTopUp struct {
	Company
	// Replayed is set when the move's idempotency key had been used for
	// the same move: nothing moved this time.
	Replayed bool `json:"replayed"`
}

// TopUpPool moves money from the reserve to the pool, at least one dollar.
// A reserve that cannot cover it answers [ErrReserveTooLow] and moves
// nothing.
func (c *Client) TopUpPool(ctx context.Context, amount USD, opts ...MoveOption) (*PoolTopUp, error) {
	if err := c.money(); err != nil {
		return nil, err
	}
	var out PoolTopUp
	if _, err := c.call(ctx, moveRequest(paygPath+"/pool/topup", amount, opts), &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// LedgerEntry is one movement of the company's money. Entries are kept for
// good.
type LedgerEntry struct {
	ID int64 `json:"id"`
	// Kind is fund_admin, fund_stripe, fund_auto, to_pool, to_user,
	// to_all, start or from_pool.
	Kind      string `json:"kind"`
	Amount    Amount `json:"amount"`
	UserID    string `json:"user_id"`
	UserEmail string `json:"user_email"`
	// Users is how many accounts a to_all move reached.
	Users int    `json:"users"`
	Note  string `json:"note"`
	// Actor is who made the move: "key:<id>", "user:<id>", "plexon" or
	// "stripe".
	Actor     string    `json:"actor"`
	PaidCents int64     `json:"paid_cents"`
	CreatedAt time.Time `json:"created_at"`
}

// LedgerPage reads one page of the company ledger, newest first. limit is up
// to 200 (zero leaves the default of 50). before is the id of an entry to
// read older than, or zero for the newest page.
func (c *Client) LedgerPage(ctx context.Context, limit int, before int64) ([]LedgerEntry, error) {
	if err := c.money(); err != nil {
		return nil, err
	}
	q := url.Values{}
	if limit > 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	if before > 0 {
		q.Set("before", strconv.FormatInt(before, 10))
	}
	var out struct {
		Entries []LedgerEntry `json:"entries"`
	}
	if _, err := c.call(ctx, request{method: http.MethodGet, path: paygPath + "/ledger", query: q}, &out); err != nil {
		return nil, err
	}
	return out.Entries, nil
}

// Ledger ranges over the whole company ledger, newest first, a page at a
// time. Stop the loop when you have read enough.
func (c *Client) Ledger(ctx context.Context) iter.Seq2[LedgerEntry, error] {
	return func(yield func(LedgerEntry, error) bool) {
		const page = 200
		var before int64
		for {
			entries, err := c.LedgerPage(ctx, page, before)
			if err != nil {
				yield(LedgerEntry{}, err)
				return
			}
			for _, e := range entries {
				if !yield(e, nil) {
					return
				}
				before = e.ID
			}
			if len(entries) < page {
				return
			}
		}
	}
}

// HistoryQuery selects part of a usage history. The zero value reads the
// newest page.
type HistoryQuery struct {
	// Limit is up to 500. Zero leaves the default of 50.
	Limit int
	// Cursor is the NextCursor of the page before, sent back exactly as
	// it came with the same From and To. Empty reads the newest page.
	Cursor string
	// From (inclusive) and To (exclusive) bound the time.
	From, To time.Time
	// Customer keeps only the calls recorded with that customer id
	// ([WithCustomer]).
	Customer string
}

func (q HistoryQuery) values() url.Values {
	v := url.Values{}
	if q.Limit > 0 {
		v.Set("limit", strconv.Itoa(q.Limit))
	}
	if q.Cursor != "" {
		v.Set("cursor", q.Cursor)
	}
	if !q.From.IsZero() {
		v.Set("from", q.From.UTC().Format(time.RFC3339Nano))
	}
	if !q.To.IsZero() {
		v.Set("to", q.To.UTC().Format(time.RFC3339Nano))
	}
	if q.Customer != "" {
		v.Set("customer", q.Customer)
	}
	return v
}

// pages ranges over a history that pages by cursor. fetch reads one page and
// answers its rows and the next cursor, empty at the end.
func pages[T any](q HistoryQuery, fetch func(HistoryQuery) ([]T, string, error)) iter.Seq2[T, error] {
	return func(yield func(T, error) bool) {
		if q.Limit <= 0 {
			q.Limit = 500
		}
		seen := map[string]bool{}
		for {
			rows, next, err := fetch(q)
			if err != nil {
				var zero T
				yield(zero, err)
				return
			}
			for _, r := range rows {
				if !yield(r, nil) {
					return
				}
			}
			if next == "" {
				return
			}
			if seen[next] {
				var zero T
				yield(zero, errors.New("plexon: the server answered the same cursor twice"))
				return
			}
			seen[next] = true
			q.Cursor = next
		}
	}
}

// PoolUsageEntry is one call that drew on the pool. Entries are kept for 90
// days.
type PoolUsageEntry struct {
	ID        int64  `json:"id"`
	UserID    string `json:"user_id"`
	UserEmail string `json:"user_email"`
	Amount    Amount `json:"amount"`
	// Task is the kind of call, such as "text".
	Task     string `json:"task"`
	Customer string `json:"customer"`
	GroupID  string `json:"group_id"`
	// Desktop is set on a person's own use (the desktop app, or a user key
	// the person made), and false on a call of your software.
	Desktop   bool      `json:"desktop"`
	CreatedAt time.Time `json:"created_at"`
}

// PoolUse selects which calls a pool usage read keeps.
type PoolUse string

const (
	// PoolUseAll keeps every call. It is the zero value.
	PoolUseAll PoolUse = ""
	// PoolUseDesktop keeps people's own use: the desktop app, and the calls
	// of a user key the person made themselves.
	PoolUseDesktop PoolUse = "desktop"
	// PoolUseSoftware keeps your software's calls: every call with your
	// company key, and with a user key your company made.
	PoolUseSoftware PoolUse = "software"
)

// PoolUsageQuery selects part of the pool usage. The other histories have no
// such filter, so it is a type of its own rather than a field they would
// ignore.
type PoolUsageQuery struct {
	HistoryQuery
	Use PoolUse
}

func (q PoolUsageQuery) values() url.Values {
	v := q.HistoryQuery.values()
	switch q.Use {
	case PoolUseDesktop:
		v.Set("desktop", "true")
	case PoolUseSoftware:
		v.Set("desktop", "false")
	}
	return v
}

// PoolUsagePage reads one page of what drew on the pool, newest first, and
// answers the cursor of the next page, empty at the end.
func (c *Client) PoolUsagePage(ctx context.Context, q PoolUsageQuery) ([]PoolUsageEntry, string, error) {
	if err := c.money(); err != nil {
		return nil, "", err
	}
	if q.Use != PoolUseAll && q.Use != PoolUseDesktop && q.Use != PoolUseSoftware {
		return nil, "", fmt.Errorf("plexon: pool use %q is not one of desktop or software", q.Use)
	}
	var out struct {
		Entries    []PoolUsageEntry `json:"entries"`
		NextCursor string           `json:"next_cursor"`
	}
	if _, err := c.call(ctx, request{method: http.MethodGet, path: paygPath + "/pool-usage", query: q.values()}, &out); err != nil {
		return nil, "", err
	}
	return out.Entries, out.NextCursor, nil
}

// PoolUsage ranges over what drew on the pool, newest first, across pages.
// Calls made while you read show only on a fresh read, and a charge still
// being written can be missing: read the newest pages again to reconcile.
func (c *Client) PoolUsage(ctx context.Context, q PoolUsageQuery) iter.Seq2[PoolUsageEntry, error] {
	return pages(q.HistoryQuery, func(h HistoryQuery) ([]PoolUsageEntry, string, error) {
		return c.PoolUsagePage(ctx, PoolUsageQuery{HistoryQuery: h, Use: q.Use})
	})
}
