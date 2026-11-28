package plexon

import (
	"context"
	"errors"
	"fmt"
	"net/http"
)

// Account is one of your users on the model routes: chat, pictures, clips,
// songs, speech, transcription, hosted tools and the balance.
//
// With a company key an Account is named by a handle, your own id for the
// user. The first paid call with a new handle creates the account and draws
// on the company pool. An Account is a small value: make one per request.
type Account struct {
	c        *Client
	handle   string
	group    string
	customer string
	err      error
}

// AccountOption sets an optional header of an account's calls.
type AccountOption func(*Account)

// WithGroup names one of your company's user groups, by id or slug. The group
// picks the marketplaces the call is served with.
func WithGroup(group string) AccountOption {
	return func(a *Account) { a.group = group }
}

// WithCustomer records your own id of whoever the call is for, such as an
// order or a tenant. It is kept for attribution only and shows in the usage
// history. It has the shape of a handle.
func WithCustomer(customer string) AccountOption {
	return func(a *Account) {
		a.customer = customer
		if customer != "" && !validHandle(customer) {
			a.err = fmt.Errorf("plexon: customer %q: %w", customer, ErrInvalidHandle)
		}
	}
}

// ErrInvalidHandle is returned, before any request is sent, for a handle or a
// customer id outside the allowed shape: 1 to 128 characters of ASCII
// letters, digits and . _ - : @ +
var ErrInvalidHandle = errors.New("plexon: not 1 to 128 characters of ASCII letters, digits and . _ - : @ +")

func validHandle(s string) bool {
	if len(s) < 1 || len(s) > 128 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case c == '.', c == '_', c == '-', c == ':', c == '@', c == '+':
		default:
			return false
		}
	}
	return true
}

// Account answers the account your handle names. It needs a company key.
// Handles are compared exactly, so "Cust-1" and "cust-1" are two accounts.
//
// A mistake in the handle is reported by the account's first call.
func (c *Client) Account(handle string, opts ...AccountOption) *Account {
	a := &Account{c: c, handle: handle}
	switch {
	case c.kind == keyUser:
		a.err = fmt.Errorf("%w: an account by handle needs a company key", ErrWrongKey)
	case !validHandle(handle):
		a.err = fmt.Errorf("plexon: handle %q: %w", handle, ErrInvalidHandle)
	}
	for _, opt := range opts {
		opt(a)
	}
	return a
}

// Self answers the account a user key belongs to. It needs a user key.
func (c *Client) Self() *Account {
	a := &Account{c: c}
	if c.kind == keyCompany {
		a.err = fmt.Errorf("%w: Self needs a user key, use Account with a handle", ErrWrongKey)
	}
	return a
}

// Handle answers the handle the account was made with, empty for Self.
func (a *Account) Handle() string { return a.handle }

func (a *Account) header() http.Header {
	h := http.Header{}
	if a.handle != "" {
		h.Set("X-Plexon-Handle", a.handle)
	}
	if a.group != "" {
		h.Set("X-Plexon-Group", a.group)
	}
	if a.customer != "" {
		h.Set("X-Plexon-Customer", a.customer)
	}
	return h
}

// call is the Client's call with the account's headers on it.
func (a *Account) call(ctx context.Context, r request, out any) (http.Header, error) {
	if a.err != nil {
		return nil, a.err
	}
	h := a.header()
	for k, vs := range r.header {
		h[k] = vs
	}
	r.header = h
	return a.c.call(ctx, r, out)
}

// Balance is what an account can spend.
type Balance struct {
	// Plan is "payg" for a pay as you go account.
	Plan string `json:"plan"`
	// Purchased is the account's own credits. It can be negative after a
	// call that cost more than was left.
	Purchased Amount `json:"purchased"`
	// Pool is the company pool the account may draw on.
	Pool Amount `json:"pool"`
	// Available is what a call can use now, never below zero.
	Available Amount `json:"available"`
	HDVoice   bool   `json:"hd_voice"`
	Unmetered bool   `json:"unmetered"`

	Marketplaces []string `json:"-"`
}

// Balance reads the account's balance. It is free. A handle nobody has used
// answers [ErrAccountNotFound]: reading never creates an account.
func (a *Account) Balance(ctx context.Context) (*Balance, error) {
	var out Balance
	h, err := a.call(ctx, request{method: http.MethodGet, path: "/api/v1/balance"}, &out)
	if err != nil {
		return nil, err
	}
	out.Marketplaces = marketplaces(h)
	return &out, nil
}
