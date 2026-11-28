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

// AccountInfo is one of your company's accounts as the company API reports
// it. ID is Plexon's id for it, which the routes by id take; Handle is yours.
type AccountInfo struct {
	ID        string     `json:"id"`
	Email     string     `json:"email"`
	Firstname string     `json:"firstname"`
	Lastname  string     `json:"lastname"`
	Handle    string     `json:"handle"`
	PaygSince *time.Time `json:"payg_since"`
	// Balance is the account's own credits. It is set in a listing.
	Balance *Amount `json:"balance,omitempty"`
}

// NewAccount describes an account to create. An account is also created by
// its first paid call with a new handle; create one here when it needs an
// email, a name, a group, a start amount of its own, or a user key.
type NewAccount struct {
	Email string `json:"email"`
	// Handle is your own id for the user. Plexon makes one when empty.
	Handle    string `json:"handle,omitempty"`
	Firstname string `json:"firstname,omitempty"`
	Lastname  string `json:"lastname,omitempty"`
	// GroupID is one of your company's user groups.
	GroupID string `json:"group_id,omitempty"`
	// Start is what the account starts with, taken from the reserve. Nil
	// uses the company's start amount.
	Start *USD `json:"start_usd,omitempty"`
	// IssueKey also creates a user key for the account.
	IssueKey bool `json:"issue_key,omitempty"`
}

// IssuedKey is a user key that was just created. Token is shown this once:
// store it now.
type IssuedKey struct {
	ID     string `json:"id"`
	Prefix string `json:"prefix"`
	Token  string `json:"token"`
}

// CreatedAccount is the answer to creating an account.
type CreatedAccount struct {
	User  AccountInfo `json:"user"`
	Start Amount      `json:"start"`
	// AccessKey is set when a key was asked for.
	AccessKey *IssuedKey `json:"access_key,omitempty"`
}

// CreateAccount creates an account. It takes no idempotency key: a second
// call with the same email answers [ErrEmailTaken], with the same handle
// [ErrHandleTaken].
func (c *Client) CreateAccount(ctx context.Context, acc NewAccount) (*CreatedAccount, error) {
	if err := c.money(); err != nil {
		return nil, err
	}
	var out CreatedAccount
	if _, err := c.call(ctx, request{method: http.MethodPost, path: paygPath + "/users", body: acc}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// AccountsQuery selects accounts to list.
type AccountsQuery struct {
	// Limit is up to 500. Zero leaves the default of 50.
	Limit  int
	Offset int
	// Search matches email, name and handle without regard to case.
	Search string
	// Handle matches one handle exactly.
	Handle string
}

// AccountsPage lists accounts and answers how many match in all.
func (c *Client) AccountsPage(ctx context.Context, q AccountsQuery) ([]AccountInfo, int, error) {
	if err := c.money(); err != nil {
		return nil, 0, err
	}
	v := url.Values{}
	if q.Limit > 0 {
		v.Set("limit", strconv.Itoa(q.Limit))
	}
	if q.Offset > 0 {
		v.Set("offset", strconv.Itoa(q.Offset))
	}
	if q.Search != "" {
		v.Set("search", q.Search)
	}
	if q.Handle != "" {
		v.Set("handle", q.Handle)
	}
	var out struct {
		Users []AccountInfo `json:"users"`
		Total int           `json:"total"`
	}
	if _, err := c.call(ctx, request{method: http.MethodGet, path: paygPath + "/users", query: v}, &out); err != nil {
		return nil, 0, err
	}
	return out.Users, out.Total, nil
}

// Accounts ranges over every account that matches, across pages. The query's
// Offset is where it starts.
func (c *Client) Accounts(ctx context.Context, q AccountsQuery) iter.Seq2[AccountInfo, error] {
	return func(yield func(AccountInfo, error) bool) {
		if q.Limit <= 0 {
			q.Limit = 500
		}
		for {
			users, total, err := c.AccountsPage(ctx, q)
			if err != nil {
				yield(AccountInfo{}, err)
				return
			}
			for _, u := range users {
				if !yield(u, nil) {
					return
				}
			}
			q.Offset += len(users)
			if len(users) == 0 || q.Offset >= total {
				return
			}
		}
	}
}

// FindAccount answers the account a handle names, or [ErrAccountNotFound]
// when nobody has used the handle. This is how you get from your own id to
// the Plexon id the routes by id take.
func (c *Client) FindAccount(ctx context.Context, handle string) (*AccountInfo, error) {
	if !validHandle(handle) {
		return nil, fmt.Errorf("plexon: handle %q: %w", handle, ErrInvalidHandle)
	}
	users, _, err := c.AccountsPage(ctx, AccountsQuery{Handle: handle, Limit: 1})
	if err != nil {
		return nil, err
	}
	if len(users) == 0 {
		return nil, &Error{Status: http.StatusNotFound, Key: KeyAccountNotFound, Message: "no account has the handle " + handle}
	}
	return &users[0], nil
}

// Movement is one change of an account's credits. Movements of model calls
// are kept for 90 days.
type Movement struct {
	ID int64 `json:"id"`
	// Kind is debit (a call), company (a top up by the company), purchase
	// or grant.
	Kind string `json:"kind"`
	// Amount is the whole sum of the movement.
	Amount Amount `json:"amount"`
	// Pool is the part of a debit the company pool paid.
	Pool      Amount    `json:"pool"`
	Task      string    `json:"task"`
	Note      string    `json:"note"`
	Customer  string    `json:"customer"`
	GroupID   string    `json:"group_id"`
	CreatedAt time.Time `json:"created_at"`
}

// AccountDetail is an account with its balance and a page of its history.
type AccountDetail struct {
	User       AccountInfo `json:"user"`
	Balance    Amount      `json:"balance"`
	Ledger     []Movement  `json:"ledger"`
	NextCursor string      `json:"next_cursor"`
}

// GetAccount reads an account by its Plexon id, with one page of its
// history, newest first. A call that carried no cost on its answer (a hosted
// tool, a stream that was cut) shows here as a debit.
func (c *Client) GetAccount(ctx context.Context, id string, q HistoryQuery) (*AccountDetail, error) {
	if err := c.money(); err != nil {
		return nil, err
	}
	if id == "" {
		return nil, errors.New("plexon: an account id is needed")
	}
	var out AccountDetail
	if _, err := c.call(ctx, request{method: http.MethodGet, path: paygPath + "/users/" + url.PathEscape(id), query: q.values()}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// AccountHistory ranges over an account's history, newest first, across
// pages.
func (c *Client) AccountHistory(ctx context.Context, id string, q HistoryQuery) iter.Seq2[Movement, error] {
	return pages(q, func(q HistoryQuery) ([]Movement, string, error) {
		d, err := c.GetAccount(ctx, id, q)
		if err != nil {
			return nil, "", err
		}
		return d.Ledger, d.NextCursor, nil
	})
}

// AccountTopUp is the answer to topping up one account.
type AccountTopUp struct {
	UserID string `json:"user_id"`
	// Balance is the account's own credits after the move. It is nil when
	// the account has left the company since.
	Balance  *Amount `json:"balance,omitempty"`
	Company  Company `json:"company"`
	Replayed bool    `json:"replayed"`
}

// TopUpAccount moves money from the reserve to one account's own credits, at
// least one dollar. id is the account's Plexon id.
func (c *Client) TopUpAccount(ctx context.Context, id string, amount USD, opts ...MoveOption) (*AccountTopUp, error) {
	if err := c.money(); err != nil {
		return nil, err
	}
	var out AccountTopUp
	if _, err := c.call(ctx, moveRequest(paygPath+"/users/"+url.PathEscape(id)+"/topup", amount, opts), &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// AllTopUp is the answer to topping up every account.
type AllTopUp struct {
	// Users is how many accounts were topped up.
	Users    int     `json:"users"`
	Total    Amount  `json:"total"`
	Company  Company `json:"company"`
	Replayed bool    `json:"replayed"`
}

// TopUpAll moves the same amount from the reserve to every account of the
// company. It is all or nothing.
func (c *Client) TopUpAll(ctx context.Context, each USD, opts ...MoveOption) (*AllTopUp, error) {
	if err := c.money(); err != nil {
		return nil, err
	}
	var out AllTopUp
	if _, err := c.call(ctx, moveRequest(paygPath+"/users/topup-all", each, opts), &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// UserKey is a user key of an account, without its secret.
type UserKey struct {
	ID         string     `json:"id"`
	Kind       string     `json:"kind"`
	Name       string     `json:"name"`
	Prefix     string     `json:"prefix"`
	CreatedAt  time.Time  `json:"created_at"`
	CreatedBy  string     `json:"created_by"`
	LastUsedAt *time.Time `json:"last_used_at"`
	RevokedAt  *time.Time `json:"revoked_at"`
}

// UserKeys lists an account's user keys, newest first, revoked ones too.
func (c *Client) UserKeys(ctx context.Context, id string) ([]UserKey, error) {
	if err := c.money(); err != nil {
		return nil, err
	}
	var out struct {
		Keys []UserKey `json:"keys"`
	}
	if _, err := c.call(ctx, request{method: http.MethodGet, path: paygPath + "/users/" + url.PathEscape(id) + "/keys"}, &out); err != nil {
		return nil, err
	}
	return out.Keys, nil
}

// CreateUserKey creates a user key for an account: a key the account's own
// software can hold, which reaches the model routes as that account and
// nothing else. name is optional, up to 100 characters.
func (c *Client) CreateUserKey(ctx context.Context, id, name string) (*IssuedKey, error) {
	if err := c.money(); err != nil {
		return nil, err
	}
	body := map[string]any{}
	if name != "" {
		body["name"] = name
	}
	var out IssuedKey
	if _, err := c.call(ctx, request{method: http.MethodPost, path: paygPath + "/users/" + url.PathEscape(id) + "/keys", body: body}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// RevokeUserKey revokes a user key. It stops working within a minute.
func (c *Client) RevokeUserKey(ctx context.Context, id, keyID string) error {
	if err := c.money(); err != nil {
		return err
	}
	_, err := c.call(ctx, request{method: http.MethodDelete, path: paygPath + "/users/" + url.PathEscape(id) + "/keys/" + url.PathEscape(keyID)}, nil)
	return err
}

// HistoryPage reads one page of the account's own history, newest first, and
// answers the cursor of the next page. It needs a user key ([Client.Self]);
// a company reads an account's history with [Client.AccountHistory].
func (a *Account) HistoryPage(ctx context.Context, q HistoryQuery) ([]Movement, string, error) {
	if a.err == nil && a.c.kind == keyCompany {
		return nil, "", fmt.Errorf("%w: an account's own history needs its user key", ErrWrongKey)
	}
	var out struct {
		Ledger     []Movement `json:"ledger"`
		NextCursor string     `json:"next_cursor"`
	}
	if _, err := a.call(ctx, request{method: http.MethodGet, path: "/auth/billing/payg/ledger", query: q.values()}, &out); err != nil {
		return nil, "", err
	}
	return out.Ledger, out.NextCursor, nil
}

// History ranges over the account's own history across pages. It needs a
// user key.
func (a *Account) History(ctx context.Context, q HistoryQuery) iter.Seq2[Movement, error] {
	return pages(q, func(q HistoryQuery) ([]Movement, string, error) {
		return a.HistoryPage(ctx, q)
	})
}
