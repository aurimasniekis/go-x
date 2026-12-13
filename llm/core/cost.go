package core

import (
	"errors"
	"fmt"
	"math/big"
	"strconv"
	"strings"
)

// CostUnit is the number of [Cost.Amount] units in one whole currency unit
// (one dollar): amounts count 1e-10 of a currency unit.
const CostUnit int64 = 10_000_000_000

// Rate is a price in currency units per million tokens, written as an exact
// decimal string such as "3.00" or "0.075". The empty Rate means "not
// priced".
type Rate string

// Pricing is the price list of one model. It is plain data: this module
// ships no prices; callers supply them or read them from a provider's model
// listing ([ModelInfo.Pricing]).
type Pricing struct {
	// Currency is the currency code, for example "USD".
	Currency string `json:"currency"`
	// Input is the price of uncached input tokens. Required when the call
	// has any.
	Input Rate `json:"input"`
	// Output is the price of output tokens. Required when the call has
	// any.
	Output Rate `json:"output"`
	// CacheRead is the price of cached input tokens read; empty means
	// the Input price.
	CacheRead Rate `json:"cache_read,omitempty"`
	// CacheWrite is the price of input tokens written to the cache;
	// empty means the Input price.
	CacheWrite Rate `json:"cache_write,omitempty"`
}

// Cost is an exact amount of money: an integer count of 1e-10 currency
// units, so it never suffers floating-point drift. The zero Cost is zero
// with no currency.
type Cost struct {
	// Currency is the currency code.
	Currency string `json:"currency"`
	// Amount is the amount in units of 1e-10 (see [CostUnit]).
	Amount int64 `json:"amount"`
}

// Errors returned by cost computation.
var (
	// ErrUnknownUsage means a category needed for pricing was not
	// reported by the provider.
	ErrUnknownUsage = errors.New("core: usage is not fully reported")
	// ErrUnpriced means tokens were used in a category with no rate.
	ErrUnpriced = errors.New("core: tokens used in a category with no rate")
	// ErrBadRate means a rate is not a non-negative decimal number.
	ErrBadRate = errors.New("core: invalid rate")
	// ErrCostOverflow means an amount does not fit in an int64.
	ErrCostOverflow = errors.New("core: cost overflows")
	// ErrCurrencyMismatch means two costs in different currencies were
	// added.
	ErrCurrencyMismatch = errors.New("core: currency mismatch")
)

// Cost prices the usage u. Input and Output must be reported; unreported
// cache categories count as zero, and Reasoning counts as extra output only
// when [Usage.OutputIncludesReasoning] is false. The sum is rounded once,
// half to even, to the nearest 1e-10 unit.
//
// It returns [ErrUnknownUsage], [ErrUnpriced], [ErrBadRate] or
// [ErrCostOverflow] when the cost cannot be computed exactly.
func (p Pricing) Cost(u Usage) (Cost, error) {
	if u.Input == nil || u.Output == nil {
		return Cost{}, ErrUnknownUsage
	}
	unc := u.UncachedInput()
	output := *u.Output
	if !u.OutputIncludesReasoning {
		output += val(u.Reasoning)
	}
	lines := []struct {
		tokens int64
		rate   Rate
	}{
		{*unc, p.Input},
		{output, p.Output},
		{val(u.CacheRead), cmpOr(p.CacheRead, p.Input)},
		{val(u.CacheWrite), cmpOr(p.CacheWrite, p.Input)},
	}
	sum := new(big.Rat)
	for _, l := range lines {
		if l.tokens == 0 {
			continue
		}
		r, err := l.rate.rat()
		if err != nil {
			return Cost{}, err
		}
		sum.Add(sum, r.Mul(r, new(big.Rat).SetInt64(l.tokens)))
	}
	// tokens * rate / 1e6 tokens, times 1e10 units per currency unit.
	sum.Mul(sum, big.NewRat(CostUnit/1_000_000, 1))
	amount, ok := roundHalfEven(sum)
	if !ok {
		return Cost{}, ErrCostOverflow
	}
	return Cost{Currency: p.Currency, Amount: amount}, nil
}

func cmpOr(a, b Rate) Rate {
	if a != "" {
		return a
	}
	return b
}

func (r Rate) rat() (*big.Rat, error) {
	if r == "" {
		return nil, ErrUnpriced
	}
	v, ok := new(big.Rat).SetString(string(r))
	if !ok || !isDecimal(string(r)) {
		return nil, fmt.Errorf("%w: %q", ErrBadRate, string(r))
	}
	return v, nil
}

// isDecimal reports whether s is digits with an optional fraction: no
// sign, exponent, fraction bar or base prefix.
func isDecimal(s string) bool {
	whole, frac, hasDot := strings.Cut(s, ".")
	digits := func(d string) bool {
		if d == "" {
			return false
		}
		for i := range len(d) {
			if d[i] < '0' || d[i] > '9' {
				return false
			}
		}
		return true
	}
	return digits(whole) && (!hasDot || digits(frac))
}

func roundHalfEven(x *big.Rat) (int64, bool) {
	num, den := x.Num(), x.Denom()
	q, rem := new(big.Int).QuoRem(num, den, new(big.Int))
	rem.Lsh(rem, 1)
	switch c := rem.CmpAbs(den); {
	case c > 0, c == 0 && q.Bit(0) == 1:
		q.Add(q, big.NewInt(1))
	}
	if !q.IsInt64() {
		return 0, false
	}
	return q.Int64(), true
}

// Add returns the sum of c and o. A zero-value operand adopts the other's
// currency; otherwise the currencies must match. It returns
// [ErrCurrencyMismatch] or [ErrCostOverflow].
func (c Cost) Add(o Cost) (Cost, error) {
	cur := c.Currency
	switch {
	case cur == "":
		cur = o.Currency
	case o.Currency != "" && o.Currency != cur:
		return Cost{}, ErrCurrencyMismatch
	}
	sum := c.Amount + o.Amount
	if (o.Amount > 0 && sum < c.Amount) || (o.Amount < 0 && sum > c.Amount) {
		return Cost{}, ErrCostOverflow
	}
	return Cost{Currency: cur, Amount: sum}, nil
}

// String formats the cost as a decimal with at least two and at most ten
// fractional digits, followed by the currency, for example "0.0123 USD".
func (c Cost) String() string {
	neg := c.Amount < 0
	abs := uint64(c.Amount)
	if neg {
		abs = -abs
	}
	whole, frac := abs/uint64(CostUnit), abs%uint64(CostUnit)
	f := strings.TrimRight(fmt.Sprintf("%010d", frac), "0")
	for len(f) < 2 {
		f += "0"
	}
	s := strconv.FormatUint(whole, 10) + "." + f
	if neg {
		s = "-" + s
	}
	if c.Currency != "" {
		s += " " + c.Currency
	}
	return s
}
