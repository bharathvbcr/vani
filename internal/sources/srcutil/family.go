package srcutil

import (
	"context"
	"strings"
	"time"
)

// Rate-limit families. Some ATSs serve every customer from one edge, and that
// edge rate limits the client across all of them, not each tenant host on its
// own. Workday is one: from the run of 2026-12-02 02:11Z on, every
// *.myworkdayjobs.com tenant the run read (wd1, wd3, wd5, wd12 and wd108 alike)
// answered its first searches and then 429, and in the run of 2026-12-03 16:30Z
// about 38 of them recorded their 429 within the same 47 seconds. The run kept
// them apart (a host slot, a pace and a throttle each), so sixteen Workday
// boards listed at once, and their retries spent the whole run's retry budget
// in about a minute, leaving every later 429 on any host to fail at once.
//
// A family is what the run shares across its hosts: how many of its boards
// list at once (cmd/vani's list gate) and one retry budget, so no family can
// spend what the run's other hosts need. The per-host throttle, pace and
// cooldowns are unchanged.

// rateFamilies maps a family name to the host suffixes that belong to it.
var rateFamilies = []struct {
	name     string
	suffixes []string
}{
	{"Workday", []string{".myworkdayjobs.com", ".myworkdaysite.com"}},
}

// RateFamily is the name of the rate-limit family host belongs to, or "" for a
// host in none. host is a bare host name; case and a trailing dot are ignored.
func RateFamily(host string) string {
	h := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	for _, f := range rateFamilies {
		for _, s := range f.suffixes {
			if len(h) > len(s) && strings.HasSuffix(h, s) {
				return f.name
			}
		}
	}
	return ""
}

// SharedRetryBudget is one retry budget several boards draw on together: a
// rate-limit family's. It nests under the budget of the context it was made
// from (the run's), so a wait is charged to it and to the run, and is refused
// when either cannot cover it. It is safe for concurrent use.
type SharedRetryBudget struct{ b *retryBudget }

// NewSharedRetryBudget returns a budget of total, nested under ctx's budget.
// name is what a refusal says is spent ("the <name>'s retry budget is spent").
func NewSharedRetryBudget(ctx context.Context, total time.Duration, name string) *SharedRetryBudget {
	parent, _ := ctx.Value(budgetKey{}).(*retryBudget)
	return &SharedRetryBudget{b: &retryBudget{left: total, name: name, parent: parent}}
}

// With returns ctx drawing on s. It takes the place of ctx's innermost budget,
// so ctx must be the context s was made from or one under it that adds no
// budget of its own; a board's own budget (WithRetryBudget) goes on top of the
// result. A nil s returns ctx.
func (s *SharedRetryBudget) With(ctx context.Context) context.Context {
	if s == nil {
		return ctx
	}
	return context.WithValue(ctx, budgetKey{}, s.b)
}
