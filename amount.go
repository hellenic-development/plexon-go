package plexon

import (
	"fmt"
	"strconv"
)

// Amount is a sum of credits as the server reports it. One credit is one US
// cent.
type Amount struct {
	// Credits is whole credits, rounded down.
	Credits int64 `json:"credits"`
	// USD is the same sum in dollars, rounded down to the cent.
	USD float64 `json:"usd"`
	// Microcredits is the exact sum: a million to the credit.
	Microcredits int64 `json:"uc"`
}

// USD is a sum of money you send, held as whole cents so that no rounding
// reaches the wire. It is written as a JSON number of dollars with two
// decimals, which is what the API takes.
type USD int64

// Dollars answers n whole dollars.
func Dollars(n int64) USD { return USD(n * 100) }

// Cents answers n cents.
func Cents(n int64) USD { return USD(n) }

// String formats the sum as dollars, such as "10.50".
func (u USD) String() string {
	n := int64(u)
	sign := ""
	if n < 0 {
		sign, n = "-", -n
	}
	return fmt.Sprintf("%s%d.%02d", sign, n/100, n%100)
}

// MarshalJSON writes the sum as a number of dollars.
func (u USD) MarshalJSON() ([]byte, error) { return []byte(u.String()), nil }

// UnmarshalJSON reads a number of dollars with at most two decimals.
func (u *USD) UnmarshalJSON(b []byte) error {
	f, err := strconv.ParseFloat(string(b), 64)
	if err != nil {
		return fmt.Errorf("plexon: an amount must be a number of dollars: %w", err)
	}
	if f < 0 {
		*u = USD(f*100 - 0.5)
	} else {
		*u = USD(f*100 + 0.5)
	}
	return nil
}

// Metered is what one call cost and what was left after it.
type Metered struct {
	// Cost is whole credits, rounded to the nearest. A chat turn often
	// rounds to 0: read CostMicrocredits for the exact cost.
	Cost int `json:"cost"`
	// CostMicrocredits is the exact cost, a million to the credit.
	CostMicrocredits int64 `json:"cost_microcredits"`
	// RateCard is "flat", "peak" or "off_peak".
	RateCard      string `json:"rate_card"`
	IncludedUsed  int    `json:"included_used"`
	IncludedLimit int    `json:"included_limit"`
	// Purchased is the account's own credits after the call. It can be
	// negative.
	Purchased int `json:"purchased"`
	// Pool is the company pool after the call, rounded down. The server
	// leaves it out when it is zero.
	Pool int `json:"pool"`
}

// Credits answers the exact cost in credits, such as 0.42528. It answers 0
// on a nil Metered, which is what an answer with no charge on it carries.
func (m *Metered) Credits() float64 {
	if m == nil {
		return 0
	}
	return float64(m.CostMicrocredits) / 1e6
}
