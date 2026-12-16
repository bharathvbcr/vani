package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/contacts"
	"github.com/bharathvbcr/Vani/internal/cover"
	"github.com/bharathvbcr/Vani/internal/decide/llmbackend"
	"github.com/bharathvbcr/Vani/internal/jarvisio"
	"github.com/bharathvbcr/Vani/internal/track"
)

const (
	jarvisIdentityTimeout = 5 * time.Second

	bankIdentFileName = "bank-identifying-words.json"
	bankIdentVersion  = 1
	maxBankIdentBytes = 512 * 1024
	maxBankIdentWords = 2000
)

type bankIdentFile struct {
	V        int      `json:"v"`
	Overflow bool     `json:"overflow"`
	Words    []string `json:"words"`
}

// bankIdentStamp captures the on-disk identity of bank-identifying-words.json
// so long-lived callers (like the daemon's wired.ownerIdentity) detect writes,
// replacements, or deletions without reading the file on every call.
type bankIdentStamp struct {
	present bool
	path    string
	info    os.FileInfo
}

func (a bankIdentStamp) equal(b bankIdentStamp) bool {
	if a.present != b.present {
		return false
	}
	if !a.present {
		return true
	}
	return a.path == b.path &&
		a.info != nil && b.info != nil &&
		os.SameFile(a.info, b.info) &&
		a.info.Size() == b.info.Size() &&
		a.info.ModTime().Equal(b.info.ModTime())
}

func bankIdentDirs() ([]string, error) {
	if envDir := strings.TrimSpace(os.Getenv("VANI_APPLY_STORE_DIR")); envDir != "" {
		if !filepath.IsAbs(envDir) {
			return nil, errors.New("owner identity: bank identity store directory must be absolute")
		}
		return []string{filepath.Clean(envDir)}, nil
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" || !filepath.IsAbs(home) {
		return nil, nil
	}
	dirs := []string{
		filepath.Join(home, "Library", "Group Containers", config.AppGroup(), "apply"),
	}
	if runtime.GOOS == "darwin" {
		dirs = append(dirs, filepath.Join(home, "Library", "Application Support", "Vani", "apply"))
	}
	return dirs, nil
}

func bankIdentFileStamp() (bankIdentStamp, error) {
	dirs, err := bankIdentDirs()
	if err != nil {
		return bankIdentStamp{}, err
	}
	for _, dir := range dirs {
		p := filepath.Join(dir, bankIdentFileName)
		fi, err := os.Stat(p)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return bankIdentStamp{}, errors.New("owner identity: bank identity file unreadable")
		}
		return bankIdentStamp{present: true, path: p, info: fi}, nil
	}
	return bankIdentStamp{}, nil
}

// loadBankIdentityWords reads the derived bank-identifying-words.json artifact
// exported by the Mac app's BankStore when present. Missing directories or a
// missing file return (nil, false, nil); any unreadable, non-regular, corrupt,
// oversized, or invalid file fails closed with a generic error that never logs
// the path or contents.
func loadBankIdentityWords() ([]string, bool, error) {
	dirs, err := bankIdentDirs()
	if err != nil {
		return nil, false, err
	}
	for _, dir := range dirs {
		root, err := os.OpenRoot(dir)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return nil, false, errors.New("owner identity: bank identity store unreadable")
		}
		f, err := root.Open(bankIdentFileName)
		if err != nil {
			root.Close()
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return nil, false, errors.New("owner identity: bank identity file unreadable")
		}
		fi, statErr := f.Stat()
		if statErr != nil || !fi.Mode().IsRegular() {
			f.Close()
			root.Close()
			return nil, false, errors.New("owner identity: bank identity file must be a regular file")
		}
		if fi.Size() > maxBankIdentBytes {
			f.Close()
			root.Close()
			return nil, false, errors.New("owner identity: bank identity file exceeds size limit")
		}
		raw, readErr := io.ReadAll(io.LimitReader(f, maxBankIdentBytes+1))
		f.Close()
		root.Close()
		if readErr != nil {
			return nil, false, errors.New("owner identity: bank identity file unreadable")
		}
		if len(raw) > maxBankIdentBytes {
			return nil, false, errors.New("owner identity: bank identity file exceeds size limit")
		}
		var doc bankIdentFile
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&doc); err != nil {
			return nil, false, errors.New("owner identity: bank identity file is corrupt")
		}
		var trailing struct{}
		if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) {
			return nil, false, errors.New("owner identity: bank identity file is corrupt")
		}
		if doc.V != bankIdentVersion {
			return nil, false, errors.New("owner identity: bank identity file has unsupported version")
		}
		if doc.Overflow {
			return nil, true, nil
		}
		if len(doc.Words) > maxBankIdentWords {
			return nil, true, nil
		}
		for _, w := range doc.Words {
			if !utf8.ValidString(w) || strings.ContainsRune(w, 0) {
				return nil, false, errors.New("owner identity: bank identity file contains invalid text")
			}
		}
		return doc.Words, false, nil
	}
	return nil, false, nil
}

// ownerIdentity unifies owner-identifying terms across track.WordsFile,
// resume letterhead terms (cover.LetterheadScrubTermsStrict), Jarvis catalog
// values, and the Mac app's derived bank-identifying-words.json artifact.
// Raw values collected here must never be logged, printed, or persisted.
type ownerIdentity struct {
	trackOwner track.Words
	scrubber   *llmbackend.Scrubber
	failClosed bool
}

// loadOwnerIdentity collects owner terms from track.LoadWords,
// cover.LetterheadScrubTermsStrict, Jarvis catalog values when Jarvis is
// installed, and bank-identifying-words.json when present. Missing optional
// files are not an error; unreadable/corrupt/oversized files or identity
// overflow return an error so callers fail closed.
func loadOwnerIdentity(ctx context.Context, cfg config.Config, stateDir string, cat contacts.Store) (*ownerIdentity, error) {
	var jterms []string
	if cat != nil {
		var err error
		jterms, err = loadJarvisIdentityValues(ctx, cat)
		if err != nil {
			return nil, err
		}
	}
	return loadOwnerIdentityWithJarvisStrings(cfg, stateDir, jterms)
}

// loadOwnerIdentityWithJarvisStrings builds an ownerIdentity from
// track.LoadWords, cover.LetterheadScrubTermsStrict, bank-identifying-words.json,
// and already-loaded Jarvis contact strings, avoiding a second Jarvis read when
// a command already loaded contacts.
func loadOwnerIdentityWithJarvisStrings(cfg config.Config, stateDir string, jarvisTerms []string) (*ownerIdentity, error) {
	words, err := track.LoadWords(track.Dir(cfg, stateDir))
	if err != nil {
		return nil, err
	}
	letterhead, err := cover.LetterheadScrubTermsStrict(cfg.KB.BaseSelection, cfg.KB.Bank)
	if err != nil {
		return nil, err
	}
	bankWords, bankOverflow, err := loadBankIdentityWords()
	if err != nil {
		return nil, err
	}
	if bankOverflow {
		return nil, fmt.Errorf("owner identity: %w", llmbackend.ErrScrubberOverflow)
	}
	var terms []string
	terms = append(terms, words.OwnerTerms()...)
	terms = append(terms, letterhead...)
	terms = append(terms, jarvisTerms...)
	terms = append(terms, bankWords...)
	sc := llmbackend.NewScrubber(terms)
	if sc.Overflow() {
		return nil, fmt.Errorf("owner identity: %w", llmbackend.ErrScrubberOverflow)
	}
	return &ownerIdentity{
		trackOwner: words.OwnerOnly(),
		scrubber:   sc,
	}, nil
}

// resolveOwnerIdentityStore selects the Jarvis contact store for ownerIdentity
// loading. When VANI_JARVIS_* is configured (or replaced in tests via
// autofillJarvisStore), it uses that store bounded by autofillJarvisTimeout;
// otherwise it falls back to openCatalog(), which reports Jarvis as not
// configured when VANI_JARVIS_* is unset.
func resolveOwnerIdentityStore(ctx context.Context) (context.Context, context.CancelFunc, contacts.Store) {
	if ctx == nil {
		ctx = context.Background()
	}
	if store, ok := autofillJarvisStore(); ok && store != nil {
		jctx, cancel := context.WithTimeout(ctx, autofillJarvisTimeout)
		return jctx, cancel, store
	}
	return ctx, func() {}, openCatalog()
}

// jarvisNotInstalled reports that Jarvis is unconfigured (no VANI_JARVIS_*
// paths set), so there are no stored Jarvis values that could be omitted.
// Missing executables, non-absolute paths, and missing banks all fail closed.
func jarvisNotInstalled(err error) bool {
	var je *jarvisio.Error
	if !errors.As(err, &je) || je.Code != jarvisio.CodeUnavailable {
		return false
	}
	return je.Message == "jarvis serve is not configured"
}

func isJarvisClient(cat contacts.Store) bool {
	switch cat.(type) {
	case jarvisio.Client, *jarvisio.Client:
		return true
	default:
		return false
	}
}

func loadJarvisIdentityValues(ctx context.Context, cat contacts.Store) ([]string, error) {
	if !jarvisStoreConfigured(cat) {
		return nil, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	jctx, cancel := context.WithTimeout(ctx, jarvisIdentityTimeout)
	defer cancel()
	keys, err := cat.List(jctx)
	if err != nil {
		// A configured jarvisio.Client (any VANI_JARVIS_* set, even partially)
		// always fails closed, matching loadJarvisContactMap. Non-Client test
		// doubles may still signal an unconfigured store via jarvisNotInstalled.
		if !isJarvisClient(cat) && jarvisNotInstalled(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("owner identity: jarvis list failed: %w", err)
	}
	values := map[string]string{}
	for _, k := range keys {
		if _, dup := values[k]; dup {
			continue
		}
		v, err := cat.Get(jctx, k)
		if err != nil {
			// A listed key whose value is not stored has nothing to redact; every
			// other read failure fails closed.
			if jarvisio.NotStored(err) {
				continue
			}
			return nil, fmt.Errorf("owner identity: jarvis read failed for key %q", k)
		}
		values[k] = v
	}
	// The same owner strings the per-command Jarvis read gives the scrubber:
	// each value, the name parts and profile URLs without their scheme.
	return jarvisContactStrings(values), nil
}

// HasIdentifying reports whether text contains any owner-identifying term from
// track.WordsFile, resume letterhead, or Jarvis. It fails closed on malformed
// UTF-8 or identity-list overflow (matching IDENT_OVERFLOW).
func (o *ownerIdentity) HasIdentifying(text string) bool {
	if o == nil {
		return false
	}
	if o.failClosed || o.scrubber.Overflow() {
		return strings.TrimSpace(text) != ""
	}
	if text == "" {
		return false
	}
	if !utf8.ValidString(text) {
		return true
	}
	if o.trackOwner.Personal && len(o.trackOwner.Found(text)) > 0 {
		return true
	}
	return o.scrubber.MatchesOwner(text)
}

// Scrubber returns the compiled Scrubber for transport-level redaction.
func (o *ownerIdentity) Scrubber() *llmbackend.Scrubber {
	if o == nil {
		return &llmbackend.Scrubber{}
	}
	if o.failClosed {
		return llmbackend.NewFailClosedScrubber()
	}
	return o.scrubber
}
