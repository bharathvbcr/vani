package srcutil

import (
	"math"
	"testing"
)

func TestPayLine(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	cases := []struct {
		name     string
		cur      string
		lo, hi   *float64
		interval string
		want     string
	}{
		{"range per year", "USD", f(120000), f(150000), "per-year-salary", "Pay range: USD 120000 – 150000 per year"},
		{"ashby interval", "usd", f(150000), f(200000), "1 YEAR", "Pay range: USD 150000 – 200000 per year"},
		{"hourly decimals", "USD", f(52.125), f(60), "per-hour-wage", "Pay range: USD 52.13 – 60 per hour"},
		{"single", "EUR", f(70000), f(70000), "", "Pay range: EUR 70000"},
		{"only min", "GBP", f(70000), nil, "", "Pay range: GBP 70000"},
		{"only max", "GBP", nil, f(90000), "monthly", "Pay range: GBP 90000 per month"},
		{"single week", "USD", f(2000), f(2500), "1 WEEK", "Pay range: USD 2000 – 2500 per week"},
		{"weekly", "USD", f(2000), f(2500), "weekly", "Pay range: USD 2000 – 2500 per week"},
		{"daily", "USD", f(400), f(500), "daily", "Pay range: USD 400 – 500 per day"},
		{"biweekly", "USD", f(4000), f(5000), "biweekly", "Pay range: USD 104000 – 130000 per year"},
		{"bi-weekly", "USD", f(4000), f(5000), "bi-weekly", "Pay range: USD 104000 – 130000 per year"},
		{"bi_weekly", "USD", f(4000), f(5000), "bi_weekly", "Pay range: USD 104000 – 130000 per year"},
		{"ashby 2 weeks", "USD", f(4000), f(5000), "2 WEEKS", "Pay range: USD 104000 – 130000 per year"},
		{"every 2 weeks", "USD", f(4000), nil, "every 2 weeks", "Pay range: USD 104000 per year"},
		{"semimonthly", "USD", f(4500), f(5500), "semimonthly", "Pay range: USD 108000 – 132000 per year"},
		{"semi-monthly", "USD", f(4500), f(5500), "semi-monthly", "Pay range: USD 108000 – 132000 per year"},
		{"semi_monthly", "USD", nil, f(5000), "semi_monthly", "Pay range: USD 120000 per year"},
		{"bimonthly ambiguous", "USD", f(4000), f(5000), "bimonthly", "Pay range: USD 4000 – 5000"},
		{"bi-monthly ambiguous", "USD", f(4000), f(5000), "bi-monthly", "Pay range: USD 4000 – 5000"},
		{"3 weeks unsupported", "USD", f(6000), f(7000), "3 weeks", "Pay range: USD 6000 – 7000"},
		{"2 months unsupported", "USD", f(8000), f(9000), "2 months", "Pay range: USD 8000 – 9000"},
		{"semi-annual unsupported", "USD", f(50000), f(60000), "semi-annual", "Pay range: USD 50000 – 60000"},
		{"quarterly unsupported", "USD", f(30000), f(40000), "quarterly", "Pay range: USD 30000 – 40000"},
		{"fortnight unknown", "USD", f(90000), f(100000), "fortnight", "Pay range: USD 90000 – 100000"},
		{"conflicting periods", "USD", f(100), f(200), "hourly or yearly", "Pay range: USD 100 – 200"},
		{"unknown interval left out", "USD", f(1), f(2), "NONE", "Pay range: USD 1 – 2"},
		{"overflow biweekly scale", "USD", f(math.MaxFloat64 / 2), f(math.MaxFloat64), "biweekly", ""},
		{"overflow semimonthly scale", "USD", f(math.MaxFloat64 / 10), f(math.MaxFloat64 / 2), "semimonthly", ""},
		{"no amounts", "USD", nil, nil, "", ""},
		{"zero and negative", "USD", f(0), f(-5), "", ""},
		{"not finite", "USD", f(math.Inf(1)), f(math.NaN()), "", ""},
		{"inverted", "USD", f(200), f(100), "", ""},
		{"no currency", "", f(1), f(2), "", ""},
		{"bad currency", "US$", f(1), f(2), "", ""},
		{"long currency", "USDX", f(1), f(2), "", ""},
	}
	for _, c := range cases {
		if got := PayLine(c.cur, c.lo, c.hi, c.interval); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}

	lo, hi := 4000.0, 5000.0
	if got := PayLine("USD", &lo, &hi, "biweekly"); got != "Pay range: USD 104000 – 130000 per year" {
		t.Fatalf("biweekly: got %q", got)
	}
	if lo != 4000.0 || hi != 5000.0 {
		t.Errorf("PayLine mutated caller pointers: lo=%v, hi=%v", lo, hi)
	}
}
