package plexon

import (
	"context"
	"errors"
	"iter"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

// Desktop access lets the people of your company use the Plexon desktop app
// from your pool, inside amounts you set for each calendar month (UTC).
//
// A person's own use is what they do signed in to the app, and the calls of a
// user key that person made themselves. Every call made with your company key,
// and with a user key your company made for an account, is your software: the
// amounts never bound it, only the pool does.
//
// What a person may still draw is the smallest of three: the pool, what is
// left of the share (the most all desktop use together may draw in a month),
// and what is left of their own amount. Their amount is the highest among the
// groups they are in, else your company's own amount, else none.

const desktopPath = paygPath + "/desktop"

// DesktopAccess is the desktop access of your company and this month's use.
type DesktopAccess struct {
	// Enabled is the switch. Off, a person who signs in spends only their
	// own credits; your software is not affected.
	Enabled bool `json:"enabled"`
	// MonthlyShare is the most the desktop app as a whole may draw from the
	// pool in a month. Nil is no ceiling; an amount of 0 lets nobody draw.
	MonthlyShare *Amount `json:"monthly_share"`
	// MemberAmount is the most each person in no group, and each person
	// whose groups set no amount, may draw in a month. Nil is no ceiling.
	MemberAmount *Amount `json:"member_amount"`
	// ResetsAt is when this month's counts start again.
	ResetsAt time.Time `json:"resets_at"`
	// DesktopThisMonth is what people's own use drew from the pool this
	// month, and SoftwareThisMonth what everything else drew.
	DesktopThisMonth  Amount `json:"desktop_this_month"`
	SoftwareThisMonth Amount `json:"software_this_month"`
	// ShareLeft is what is left of the share this month, nil with no share.
	ShareLeft *Amount `json:"share_left"`
	// Groups is every user group of the company, with or without an amount.
	Groups []DesktopGroup `json:"groups"`
	// NoGroup is the people in no group.
	NoGroup DesktopNoGroup `json:"no_group"`
}

// DesktopGroup is one user group and what its members may draw.
type DesktopGroup struct {
	GroupID string `json:"group_id"`
	Slug    string `json:"slug"`
	Name    string `json:"name"`
	// Amount is the most each member may draw in a month. Nil follows the
	// company's own amount.
	Amount *Amount `json:"amount"`
	// Members counts your pay as you go accounts in the group and the
	// people in it whose desktop access you pay for, each once.
	Members int `json:"members"`
	// Spent is what was drawn this month under this group's amount.
	Spent Amount `json:"spent"`
}

// DesktopNoGroup is the people in no group.
type DesktopNoGroup struct {
	Members int `json:"members"`
	// Spent is every draw made this month under the company's own amount,
	// which includes people whose groups set no amount.
	Spent Amount `json:"spent"`
}

// DesktopAccess reads your company's desktop access: the switch, the share,
// the company's own amount, this month's use and every group.
func (c *Client) DesktopAccess(ctx context.Context) (*DesktopAccess, error) {
	if err := c.money(); err != nil {
		return nil, err
	}
	var out DesktopAccess
	if _, err := c.call(ctx, request{method: http.MethodGet, path: desktopPath}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// desktopPatch is the body of a desktop access change. A key that is not in
// the map is left as it is; a nil value empties an amount.
type desktopPatch map[string]any

// DesktopChange is one change of [Client.SetDesktopAccess].
type DesktopChange func(desktopPatch)

// WithDesktopEnabled turns desktop access on or off. On, people who sign in
// draw your pool inside the amounts you set.
func WithDesktopEnabled(on bool) DesktopChange {
	return func(p desktopPatch) { p["enabled"] = on }
}

// WithMonthlyShare sets the most the desktop app as a whole may draw from the
// pool in a month: 0 or more, at most two decimals, at most 1,000,000 dollars.
// An amount of 0 lets nobody draw.
func WithMonthlyShare(amount USD) DesktopChange {
	return func(p desktopPatch) { p["monthly_share_usd"] = amount }
}

// WithoutMonthlyShare takes the share away: the desktop app may draw the
// whole pool.
func WithoutMonthlyShare() DesktopChange {
	return func(p desktopPatch) { p["monthly_share_usd"] = nil }
}

// WithMemberAmount sets your company's own amount, the most each person in no
// group may draw in a month (and each person whose groups set none). The
// limits are those of [WithMonthlyShare]. An amount of 0 lets none of them draw.
func WithMemberAmount(amount USD) DesktopChange {
	return func(p desktopPatch) { p["member_amount_usd"] = amount }
}

// WithoutMemberAmount takes your company's own amount away: people it applied
// to may draw up to the share, or the whole pool with no share.
func WithoutMemberAmount() DesktopChange {
	return func(p desktopPatch) { p["member_amount_usd"] = nil }
}

// SetDesktopAccess changes the switch, the share or your company's own
// amount, and answers the desktop access after the change. What no change
// names is left as it is, so a call that only turns the switch on keeps every
// amount. When two changes name the same field, the later one wins. With no
// change nothing is written.
//
// The server checks every field before it writes any. An amount it refuses
// answers 400 [KeyInvalidAmount] and changes nothing.
func (c *Client) SetDesktopAccess(ctx context.Context, changes ...DesktopChange) (*DesktopAccess, error) {
	if err := c.money(); err != nil {
		return nil, err
	}
	body := desktopPatch{}
	for _, change := range changes {
		change(body)
	}
	var out DesktopAccess
	if _, err := c.call(ctx, request{method: http.MethodPut, path: desktopPath, body: body}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// SetGroupAmount sets the most each member of a user group may draw in a
// month: 0 or more, at most two decimals, at most 1,000,000 dollars. An amount
// of 0 lets none of the group's members draw. A person in several groups gets the
// highest of their amounts. groupID is the group's id; a group that is not
// your company's answers [ErrGroupNotFound].
func (c *Client) SetGroupAmount(ctx context.Context, groupID string, amount USD) (*DesktopGroup, error) {
	return c.groupAmount(ctx, groupID, &amount)
}

// ClearGroupAmount takes a group's amount away: its members follow your
// company's own amount. A group that is not your company's answers
// [ErrGroupNotFound].
func (c *Client) ClearGroupAmount(ctx context.Context, groupID string) (*DesktopGroup, error) {
	return c.groupAmount(ctx, groupID, nil)
}

// groupAmount writes one group's amount. Nil is sent as null, which empties
// it; the exported calls keep the two apart so that no caller sends a nil by
// accident.
func (c *Client) groupAmount(ctx context.Context, groupID string, amount *USD) (*DesktopGroup, error) {
	if err := c.money(); err != nil {
		return nil, err
	}
	if groupID == "" {
		return nil, errors.New("plexon: a group id is needed")
	}
	var out DesktopGroup
	r := request{method: http.MethodPut, path: desktopPath + "/groups/" + url.PathEscape(groupID), body: map[string]any{"amount_usd": amount}}
	if _, err := c.call(ctx, r, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// AmountFrom says where the amount that applies to a person comes from.
type AmountFrom string

const (
	// AmountFromGroup is the highest amount among the person's groups.
	AmountFromGroup AmountFrom = "group"
	// AmountFromCompany is your company's own amount.
	AmountFromCompany AmountFrom = "company"
	// AmountFromNone is no amount: the person may draw up to the share, or
	// the whole pool with no share.
	AmountFromNone AmountFrom = "none"
)

// DesktopMember is one person and what they may draw this month.
type DesktopMember struct {
	UserID    string `json:"user_id"`
	Email     string `json:"email"`
	Firstname string `json:"firstname"`
	Lastname  string `json:"lastname"`
	Handle    string `json:"handle"`
	// Groups is every user group of the company the person is in.
	Groups []DesktopMemberGroup `json:"groups"`
	// Amount is the amount that applies, nil for none.
	Amount     *Amount    `json:"amount"`
	AmountFrom AmountFrom `json:"amount_from"`
	// AmountGroupID is the group whose amount applies, when AmountFrom is
	// AmountFromGroup.
	AmountGroupID string `json:"amount_group_id"`
	// Drawn is what the person's own use drew from the pool this month, and
	// Left what it may still draw: 0 while the switch is off.
	Drawn Amount `json:"drawn"`
	Left  Amount `json:"left"`
}

// DesktopMemberGroup names one group of a [DesktopMember].
type DesktopMemberGroup struct {
	GroupID string `json:"group_id"`
	Slug    string `json:"slug"`
	Name    string `json:"name"`
}

// DesktopMembersQuery selects people to list.
type DesktopMembersQuery struct {
	// GroupID keeps the members of one group. A group that is not your
	// company's lists nobody.
	GroupID string
	// Limit is up to 500. Zero leaves the default of 50.
	Limit  int
	Offset int
}

// DesktopMembersPage lists your pay as you go accounts and the people whose
// desktop access you pay for, each once, with what applies to each this
// month, and answers how many match in all.
func (c *Client) DesktopMembersPage(ctx context.Context, q DesktopMembersQuery) ([]DesktopMember, int, error) {
	if err := c.money(); err != nil {
		return nil, 0, err
	}
	v := url.Values{}
	if q.GroupID != "" {
		v.Set("group_id", q.GroupID)
	}
	if q.Limit > 0 {
		v.Set("limit", strconv.Itoa(q.Limit))
	}
	if q.Offset > 0 {
		v.Set("offset", strconv.Itoa(q.Offset))
	}
	var out struct {
		Members []DesktopMember `json:"members"`
		Total   int             `json:"total"`
	}
	if _, err := c.call(ctx, request{method: http.MethodGet, path: desktopPath + "/members", query: v}, &out); err != nil {
		return nil, 0, err
	}
	return out.Members, out.Total, nil
}

// DesktopMembers ranges over every person that matches, across pages. The
// query's Offset is where it starts.
func (c *Client) DesktopMembers(ctx context.Context, q DesktopMembersQuery) iter.Seq2[DesktopMember, error] {
	return func(yield func(DesktopMember, error) bool) {
		if q.Limit <= 0 {
			q.Limit = 500
		}
		for {
			members, total, err := c.DesktopMembersPage(ctx, q)
			if err != nil {
				yield(DesktopMember{}, err)
				return
			}
			for _, m := range members {
				if !yield(m, nil) {
					return
				}
			}
			q.Offset += len(members)
			if len(members) == 0 || q.Offset >= total {
				return
			}
		}
	}
}
