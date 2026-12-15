package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/track"
)

// onboardInput and onboardIsTTY are seams for tests so interactive and
// non-interactive behavior can be verified without a real terminal.
var (
	onboardInput io.Reader   = os.Stdin
	onboardIsTTY func() bool = stdinIsTerminal
)

type onboardReply struct {
	Config               string `json:"config"`
	StateDir             string `json:"state_dir"`
	ConfigCreated        bool   `json:"config_created"`
	Timezone             string `json:"timezone"`
	BoardAdded           string `json:"board_added,omitempty"`
	Boards               int    `json:"boards"`
	TargetSummarySet     bool   `json:"target_summary_set"`
	IdentifyingWordsPath string `json:"identifying_words_path,omitempty"`
	IdentifyingWordsOK   bool   `json:"identifying_words_ok"`
	ConfigCheckOK        bool   `json:"config_check_ok"`
	ListOnlyRan          bool   `json:"list_only_ran"`
	ListOnlyError        string `json:"list_only_error,omitempty"`
	failure
}

// cmdOnboard walks a new user through initial Vani setup in one command:
// init, starter board (watchlist add --allow-host), target_summary,
// identifying-words.txt (asked for on a terminal only: terms are never taken from
// argv), config check, and a zero-spend run-once --list-only pass.
// When stdin is not a TTY, flags must supply the values or it exits cleanly
// with a non-interactive error.
func (e *env) cmdOnboard(args []string) error {
	fs := e.newFlags("onboard")
	ats := fs.String("ats", "", "starter board ATS code (e.g. gh, lv, ab)")
	token := fs.String("token", "", "starter board token (e.g. stripe)")
	company := fs.String("company", "", "starter board company display name")
	skipBoard := fs.Bool("skip-board", false, "skip adding a starter board")
	targetSummary := fs.String("target-summary", "", "non-identifying target_summary describing desired roles")
	skipFetch := fs.Bool("skip-fetch", false, "skip the verification run-once --list-only fetch")
	asJSON := e.jsonFlag(fs, "structured onboarding summary on stdout")
	if err := parse(fs, args); err != nil {
		return err
	}

	hasBoardFlags := *ats != "" || *token != "" || *company != ""
	if hasBoardFlags && (*ats == "" || *token == "" || *company == "") {
		return usagef("onboard: --ats, --token and --company must all be provided together")
	}
	nonInteractiveFlags := hasBoardFlags || *skipBoard || *targetSummary != "" || *skipFetch

	tty := onboardIsTTY()
	if !tty && !nonInteractiveFlags {
		return fmt.Errorf("onboard: stdin is not a TTY; run in an interactive terminal or pass flags (--ats, --token, --company, --target-summary, --skip-board, --skip-fetch)")
	}

	var reader *bufio.Reader
	if tty {
		reader = bufio.NewReader(onboardInput)
	}
	prompt := func(label, defaultVal string) (string, error) {
		if reader == nil {
			return defaultVal, nil
		}
		if defaultVal != "" {
			fmt.Fprintf(e.stderr, "%s [%s]: ", label, defaultVal)
		} else {
			fmt.Fprintf(e.stderr, "%s: ", label)
		}
		line, err := reader.ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return "", err
		}
		line = strings.TrimSpace(line)
		if line == "" {
			return defaultVal, nil
		}
		return line, nil
	}

	reply := onboardReply{
		Config:   e.configPath,
		StateDir: e.stateDir,
	}

	// Step 1: init config if missing.
	def := config.Default()
	def.Schedule.Timezone = config.DetectTimezone()
	err := config.Create(e.configPath, def)
	switch {
	case err == nil:
		reply.ConfigCreated = true
		if !*asJSON {
			fmt.Fprintf(e.stdout, "1/5 initialized %s (timezone: %s)\n", e.configPath, def.Schedule.Timezone)
		}
	case errors.Is(err, os.ErrExist):
		if !*asJSON {
			fmt.Fprintf(e.stdout, "1/5 using existing config %s\n", e.configPath)
		}
	default:
		return e.reply(*asJSON, &reply, err, nil)
	}

	cfg, err := e.loadConfig()
	if err != nil {
		return e.reply(*asJSON, &reply, err, nil)
	}
	reply.Timezone = cfg.Schedule.Timezone
	reply.Boards = len(cfg.Watchlist)

	// Step 2: starter board via watchlist add --allow-host.
	boardATS, boardToken, boardCompany := strings.TrimSpace(*ats), strings.TrimSpace(*token), strings.TrimSpace(*company)
	if !*skipBoard && !hasBoardFlags && tty && len(cfg.Watchlist) == 0 {
		if !*asJSON {
			fmt.Fprintf(e.stderr, "\nStep 2/5: Add a starter board (leave ATS blank to skip)\n")
		}
		boardATS, err = prompt("  ATS code (e.g. gh, lv, ab)", "")
		if err != nil {
			return e.reply(*asJSON, &reply, err, nil)
		}
		if boardATS != "" {
			boardToken, err = prompt("  Board token (e.g. stripe)", "")
			if err != nil {
				return e.reply(*asJSON, &reply, err, nil)
			}
			boardCompany, err = prompt("  Company name (e.g. Stripe)", boardToken)
			if err != nil {
				return e.reply(*asJSON, &reply, err, nil)
			}
		}
	}
	if boardATS != "" && boardToken != "" && boardCompany != "" {
		b := sources.Board{
			ATS:     posting.ATS(boardATS),
			Token:   boardToken,
			Company: boardCompany,
		}
		if err := config.ValidBoard(b); err != nil {
			return e.reply(*asJSON, &reply, usagef("onboard: invalid board: %v", err), nil)
		}
		if err := e.updateConfig(func(c *config.Config) error {
			return addBoard(c, b, true)
		}); err != nil {
			return e.reply(*asJSON, &reply, err, nil)
		}
		reply.BoardAdded = fmt.Sprintf("%s/%s", b.ATS, b.Token)
		if !*asJSON {
			fmt.Fprintf(e.stdout, "2/5 added board %s/%s (%s)\n", b.ATS, b.Token, b.Company)
		}
	} else if !*asJSON {
		fmt.Fprintf(e.stdout, "2/5 watchlist has %d board(s)\n", len(cfg.Watchlist))
	}

	// Reload config after board update.
	cfg, err = e.loadConfig()
	if err != nil {
		return e.reply(*asJSON, &reply, err, nil)
	}
	reply.Boards = len(cfg.Watchlist)

	// Step 3: target_summary and identifying-words.txt.
	summary := strings.TrimSpace(*targetSummary)
	if summary == "" && tty && track.Blank(cfg.TargetSummary) {
		if !*asJSON {
			fmt.Fprintf(e.stderr, "\nStep 3/5: Target summary (non-identifying description of roles you want; leave blank to skip)\n")
		}
		summary, err = prompt("  target_summary", "")
		if err != nil {
			return e.reply(*asJSON, &reply, err, nil)
		}
	}

	dir := track.Dir(cfg, e.stateDir)
	wordsPath := filepath.Join(dir, track.WordsFile)
	reply.IdentifyingWordsPath = wordsPath

	effectiveSummary := cfg.TargetSummary
	if summary != "" {
		effectiveSummary = summary
	}

	// Identifying terms are asked for on a terminal only, never taken from argv
	// (a process list and a shell history would keep them). Off a terminal they
	// come from `vani config target-summary --set-words` (stdin). Terms are merged
	// into the list that is there.
	if !track.Blank(effectiveSummary) && tty {
		w, werr := track.LoadWords(dir)
		if werr == nil && !w.Personal {
			if !*asJSON {
				fmt.Fprintf(e.stderr, "\nStep 3b/5: Create %s (comma-separated identifying words such as your name/email; never sent to models)\n", wordsPath)
			}
			wordsRaw, perr := prompt("  identifying words", "")
			if perr != nil {
				return e.reply(*asJSON, &reply, perr, nil)
			}
			if wordsRaw != "" {
				lines := strings.ReplaceAll(wordsRaw, ",", "\n")
				if err := writeIdentifyingWords(cfg, e.stateDir, lines, false); err != nil {
					return e.reply(*asJSON, &reply, err, nil)
				}
			}
		}
	}

	if summary != "" {
		// The summary is checked against the identifying-words list inside the
		// update, so a summary that fails is refused and never saved.
		if err := e.updateConfig(func(c *config.Config) error {
			c.TargetSummary = summary
			return checkPromptSummary(*c, e.stateDir, false)
		}); err != nil {
			return e.reply(*asJSON, &reply, err, nil)
		}
		reply.TargetSummarySet = true
		if !*asJSON {
			fmt.Fprintf(e.stdout, "3/5 saved target_summary\n")
		}
	} else if !track.Blank(cfg.TargetSummary) {
		reply.TargetSummarySet = true
		if !*asJSON {
			fmt.Fprintf(e.stdout, "3/5 keeping existing target_summary\n")
		}
	} else if !*asJSON {
		fmt.Fprintf(e.stdout, "3/5 target_summary left empty (generic ranking default)\n")
	}

	// Step 4: config check (including checkPromptSummary).
	cfg, err = e.loadConfig()
	if err != nil {
		return e.reply(*asJSON, &reply, err, nil)
	}
	if err := checkPromptSummary(cfg, e.stateDir, false); err != nil {
		return e.reply(*asJSON, &reply, err, nil)
	}
	// Whether the owner's list has terms, as LoadWords reads it; a summary-less
	// config passes the check above with none, and that is not "words ok".
	if w, werr := track.LoadWords(track.Dir(cfg, e.stateDir)); werr == nil {
		reply.IdentifyingWordsOK = w.Personal
	}
	reply.ConfigCheckOK = true
	if !*asJSON {
		fmt.Fprintf(e.stdout, "4/5 config check passed (%d boards, %d allowed hosts)\n", len(cfg.Watchlist), len(cfg.AllowedHosts))
	}

	// Step 5: verification run-once --list-only pass (zero model spend).
	if !*skipFetch {
		if len(cfg.Watchlist) == 0 {
			if !*asJSON {
				fmt.Fprintf(e.stdout, "5/5 skipped --list-only fetch (no boards in watchlist yet)\n")
			}
		} else {
			reply.ListOnlyRan = true
			if !*asJSON {
				fmt.Fprintf(e.stdout, "5/5 running zero-spend verification fetch (run-once --list-only)...\n")
			}
			opts := runOptions{ListOnly: true, NoDigest: true}
			app, err := buildApp(cfg, e.stateDir, e.stderr)
			if err != nil {
				reply.ListOnlyError = oneLine(err.Error(), 300)
				return e.reply(*asJSON, &reply, err, nil)
			}
			defer app.close()
			e.bindLive(app)
			ctx, stop := signalContext()
			defer stop()
			runErr := e.textToStderr(*asJSON, func() error {
				return e.dailyJob(app, cfg, triggerManual, opts)(ctx)
			})
			if runErr != nil {
				reply.ListOnlyError = oneLine(runErr.Error(), 300)
				return e.reply(*asJSON, &reply, runErr, nil)
			}
			if !*asJSON {
				fmt.Fprintf(e.stdout, "5/5 verification fetch complete\n")
			}
		}
	} else if !*asJSON {
		fmt.Fprintf(e.stdout, "5/5 skipped --list-only fetch (--skip-fetch)\n")
	}

	return e.reply(*asJSON, &reply, nil, func() {
		fmt.Fprintf(e.stdout, "onboard complete: %s (%d boards)\n", e.configPath, reply.Boards)
	})
}
