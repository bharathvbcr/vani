package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/bharathvbcr/Vani/internal/egress"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/adzuna"
	"github.com/bharathvbcr/Vani/internal/sources/dice"
	"github.com/bharathvbcr/Vani/internal/sources/himalayas"
	"github.com/bharathvbcr/Vani/internal/sources/ziprecruiter"
)

const (
	sourceVerifyTimeout  = 45 * time.Second
	defaultVerifyQuery   = sources.DefaultVerifyQuery
	defaultAdzunaCountry = sources.DefaultAdzunaCountry
)

type verifyOptions struct {
	Query       string
	Country     string
	StateDir    string
	AdzunaCreds func(ctx context.Context) (string, string, error)
	HmlCreds    func(ctx context.Context) (string, error)
	Wait        func(ctx context.Context, d time.Duration) error
	Now         func() time.Time
}

func (e *env) cmdSource(args []string) error {
	if len(args) == 0 || args[0] != "verify" {
		return usagef("source: expected subcommand \"verify <hm|dc|ad|zr>\"")
	}
	fs := e.newFlags("source verify")
	asJSON := e.jsonFlag(fs, "one JSON object on stdout with check results and updated readiness tier")
	query := fs.String("query", defaultVerifyQuery, "bounded search term for the read-only verification probe")
	country := fs.String("country", defaultAdzunaCountry, "Adzuna country code (e.g. us, gb) when verifying ad")
	if err := parsePositional(fs, args[1:]); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return usagef("source verify: expected one job board adapter key: hm, dc, ad or zr")
	}
	ats := posting.ATS(strings.ToLower(strings.TrimSpace(fs.Arg(0))))
	host, err := verifyHostFor(ats)
	if err != nil {
		return usagef("source verify: %v", err)
	}
	client, err := egress.New(egress.Config{
		AllowedHosts: []string{host},
		Timeout:      20 * time.Second,
	})
	if err != nil {
		return fmt.Errorf("source verify: egress: %w", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), sourceVerifyTimeout)
	defer cancel()

	w := &wired{stateDir: e.stateDir, warn: e.stderr}
	opts := verifyOptions{
		Query:       strings.TrimSpace(*query),
		Country:     strings.ToLower(strings.TrimSpace(*country)),
		StateDir:    e.stateDir,
		AdzunaCreds: w.adzunaCredentials,
		HmlCreds:    w.himalayasCredentials,
		Now:         now,
	}
	return e.replyVerify(*asJSON, verifySourceWith(ctx, ats, client, opts))
}

// replyVerify writes a verification result and returns the command's exit
// error. A failed result is written too, checks and all, so the reader sees
// which check failed: as text, then the error, and as JSON the result itself
// (its error naming the failed checks when no command-level error was set),
// with the exit still nonzero.
func (e *env) replyVerify(asJSON bool, res sources.VerifyResult) error {
	if res.OK {
		return e.reply(asJSON, res, nil, func() {
			printVerifyResult(e.stdout, res)
		})
	}
	if res.Error == "" {
		var failed []string
		for _, c := range res.Checks {
			if !c.OK {
				failed = append(failed, c.Name)
			}
		}
		res.Error = fmt.Sprintf("source verify %s failed", res.ATS)
		if len(failed) > 0 {
			res.Error += ": " + strings.Join(failed, ", ")
		}
	}
	cmdErr := errors.New(res.Error)
	if asJSON {
		return e.writeReply(res, cmdErr)
	}
	printVerifyResult(e.stdout, res)
	return cmdErr
}

func printVerifyResult(w interface{ Write([]byte) (int, error) }, res sources.VerifyResult) {
	status := "PASS"
	if !res.OK {
		status = "FAIL"
	}
	fmt.Fprintf(w, "source verify %s (%s): %s [tier=%s]\n", res.ATS, res.Name, status, res.Tier)
	for _, c := range res.Checks {
		mark := "ok"
		if !c.OK {
			mark = "FAIL"
		}
		if c.Detail != "" {
			fmt.Fprintf(w, "  %-24s %-4s %s\n", c.Name, mark, c.Detail)
		} else {
			fmt.Fprintf(w, "  %-24s %s\n", c.Name, mark)
		}
	}
}

func verifyHostFor(ats posting.ATS) (string, error) {
	switch ats {
	case posting.Himalayas:
		return himalayas.Host, nil
	case posting.Dice:
		return "mcp.dice.com", nil
	case posting.Adzuna:
		return adzuna.Host, nil
	case posting.ZipRecruiter:
		return "api.ziprecruiter.com", nil
	default:
		return "", fmt.Errorf("unsupported adapter %q (expected one of: hm, dc, ad, zr)", ats)
	}
}

func verifierFor(ats posting.ATS) (sources.Verifier, error) {
	switch ats {
	case posting.Adzuna:
		return adzuna.Verifier(), nil
	case posting.Himalayas:
		return himalayas.Verifier(), nil
	case posting.Dice:
		return dice.Verifier(), nil
	case posting.ZipRecruiter:
		return ziprecruiter.Verifier(), nil
	default:
		return nil, fmt.Errorf("unsupported adapter %q (expected hm, dc, ad, or zr)", ats)
	}
}

// verifySourceWith runs bounded, read-only verification checks for ats through
// d and updates <stateDir>/sources/readiness.json on completion.
func verifySourceWith(ctx context.Context, ats posting.ATS, d egress.Doer, opts verifyOptions) sources.VerifyResult {
	if opts.Query == "" {
		opts.Query = defaultVerifyQuery
	}
	if opts.Country == "" {
		opts.Country = defaultAdzunaCountry
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	base, _ := sources.DefaultReadinessOf(ats)
	curTier := base.Tier
	if cur, ok := readinessOf(opts.StateDir, ats); ok {
		curTier = cur.Tier
	}
	v, err := verifierFor(ats)
	if err != nil {
		return sources.VerifyResult{
			ATS:   ats,
			Name:  base.Name,
			Tier:  curTier,
			Error: err.Error(),
		}
	}
	res := v.Verify(ctx, d, sources.VerifyOptions{
		Query:       opts.Query,
		Country:     opts.Country,
		AdzunaCreds: opts.AdzunaCreds,
		HmlCreds:    opts.HmlCreds,
		Wait:        opts.Wait,
		Now:         nowFn,
	})
	if res.ATS == "" {
		res.ATS = ats
	}
	if res.Name == "" {
		res.Name = base.Name
	}
	sources.FinalizeVerifyResult(&res)
	at := nowFn().UTC()
	if res.OK {
		if opts.StateDir != "" {
			// The promotion is the command's result: a probe that passed but
			// could not record Verified leaves scheduled listing on the old
			// tier, so it is reported as a failure, not a pass.
			if err := saveBoardReadiness(opts.StateDir, ats, sources.ReadinessVerified, "live probe passed", at); err != nil {
				res.OK = false
				res.Tier = curTier
				res.VerifiedAt = time.Time{}
				res.Error = fmt.Sprintf("probe passed but readiness was not saved: %v", err)
				return res
			}
		}
		res.Tier = sources.ReadinessVerified
		res.VerifiedAt = at
		return res
	}
	if res.Tier == "" {
		res.Tier = curTier
	}
	if res.Tier == sources.ReadinessQuarantined && opts.StateDir != "" {
		if err := saveBoardReadiness(opts.StateDir, ats, sources.ReadinessQuarantined, res.Error, at); err != nil {
			res.Error = strings.TrimSpace(res.Error + "; readiness was not saved: " + err.Error())
			// The quarantine is not on disk, so the scheduler still reads the
			// saved tier: report that one, re-read in case the failure came
			// after the file was replaced.
			res.Tier = base.Tier
			if cur, ok := readinessOf(opts.StateDir, ats); ok {
				res.Tier = cur.Tier
			}
		}
	}
	return res
}
