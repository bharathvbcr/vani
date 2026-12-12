package main

import (
	"context"
	"fmt"
	"time"

	"github.com/bharathvbcr/Vani/internal/egress"
	"github.com/bharathvbcr/Vani/internal/sources/adzuna"
)

// sourceVerifyDoer builds the egress.Doer for `vani source verify`. Tests
// replace it to exercise the command offline without live network calls.
var sourceVerifyDoer = func(hosts []string) (egress.Doer, error) {
	return egress.New(egress.Config{AllowedHosts: hosts})
}

// sourceVerifyWait spaces verification requests. Tests replace it to skip real sleeps.
var sourceVerifyWait func(ctx context.Context, d time.Duration) error

func (e *env) cmdSource(args []string) error {
	if len(args) == 0 || args[0] != "verify" {
		return usagef("source: expected subcommand \"verify\"")
	}
	return e.cmdSourceVerify(args[1:])
}

func (e *env) cmdSourceVerify(args []string) error {
	if len(args) == 0 {
		return usagef("source verify: expected source code (ad)")
	}
	switch args[0] {
	case "ad", "adzuna":
		return e.cmdSourceVerifyAdzuna(args[1:])
	default:
		return usagef("source verify: unsupported source %q (supported: ad)", args[0])
	}
}

func (e *env) cmdSourceVerifyAdzuna(args []string) error {
	fs := e.newFlags("source verify ad")
	country := fs.String("country", "gb", "Adzuna country code (e.g. gb, us)")
	search := fs.String("search", "software engineer", "search term to test")
	asJSON := e.jsonFlag(fs, "verification report as JSON (never includes credentials)")
	if err := parse(fs, args); err != nil {
		return err
	}
	d, err := sourceVerifyDoer([]string{adzuna.Host})
	if err != nil {
		return fmt.Errorf("source verify ad: %w", err)
	}
	w := &wired{warn: e.stderr}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	rep, err := adzuna.Verify(ctx, d, adzuna.Options{
		Credentials: w.adzunaCredentials,
		Wait:        sourceVerifyWait,
	}, *country, *search)
	return e.reply(*asJSON, rep, err, func() {
		fmt.Fprintf(e.stdout, "adzuna (%s) %q: %d requests, page 1 decoded %d/%d rows (%d no company, %d bad)\n",
			rep.Country, rep.Term, rep.Requests, rep.Page1Decoded, rep.Page1Rows, rep.Page1NoCompany, rep.Page1BadRows)
		fmt.Fprintf(e.stdout, "  count: call1=%d call2=%d drift=%d\n", rep.CountFirst, rep.CountSecond, rep.CountDrift)
		fmt.Fprintf(e.stdout, "  past last page (%d): empty=%v rows=%d\n", rep.PastLastPage, rep.PastLastPageEmpty, rep.PastLastPageRows)
		fmt.Fprintf(e.stdout, "  redirect_url stability (%d overlap): raw_stable=%v stable_link_stable=%v\n",
			rep.Overlap, rep.RawRedirectStable, rep.StableLinkStable)
	})
}
