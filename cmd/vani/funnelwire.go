package main

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/decide/jdtriage"
	"github.com/bharathvbcr/Vani/internal/digest"
	"github.com/bharathvbcr/Vani/internal/jobcategory"
	"github.com/bharathvbcr/Vani/internal/pipeline"
	"github.com/bharathvbcr/decide"
)

// notesBudgetFile is the notes' own daily cap, a file beside the OpenRouter
// triage cap (jev.json). Two files, so spending one never moves the other.
const notesBudgetFile = "jev-notes.json"

// triageModelID names everything a triage reading depends on besides the
// posting: the backends that may answer, and the question they are asked (the
// shared fixture and the target summary). A reading is inherited only under
// the same id, so changing a model, a backend order or the summary re-asks.
//
// It does not name the Lappi model's version, and cannot: the config locates
// Lappi only by its socket, and neither the decide contract's Answer nor its
// LappiCalib carries a version, so nothing at the call site knows which
// checkpoint answered. After a Lappi retrain a stored Lappi score is judged
// against the current min_lappi_score as if the same model had made it (the
// read cache has the same blind spot). Naming a version needs the decide
// contract to carry one; adding a placeholder here would change every id and
// discard every cached reading for no information. Lappi serves no slot live
// today.
func triageModelID(cfg config.Config) string {
	h := sha256.New()
	h.Write(jdtriage.FixtureJSON)
	h.Write([]byte{0})
	h.Write([]byte(cfg.TargetSummary))
	h.Write([]byte{0})
	// The triager also asks the job-category slot (see runner), so the
	// question's shape is part of what a reading depends on.
	extra := jobcategory.DecideSlot()
	h.Write([]byte(fmt.Sprintf("%s=%v", extra.Name, extra.Options)))
	// When the additive domain_fit slot is enabled, fold its full definition
	// into the context hash so cached readings stay isolated from v2-only runs.
	if cfg.Decide.DomainFit {
		df := jdtriage.DomainFitSlot()
		h.Write([]byte{0})
		h.Write([]byte(fmt.Sprintf("%s=%v", df.Name, df.Options)))
		h.Write([]byte{0})
		h.Write([]byte(jdtriage.DomainFitPrompt))
		for _, o := range jdtriage.DomainFitOptions {
			h.Write([]byte{0})
			h.Write([]byte(o.Value))
			h.Write([]byte{0})
			h.Write([]byte(o.Description))
		}
	}
	if cfg.Decide.EscalateEnabled() {
		h.Write([]byte{0})
		h.Write([]byte("escalate=on;below_p=" + strconv.FormatFloat(cfg.Decide.EscalateBelowP(), 'g', -1, 64) +
			";max_per_run=" + strconv.Itoa(cfg.Decide.EscalateMaxPerRun())))
	}
	if cfg.Decide.Local != nil && cfg.Decide.Local.Server != nil {
		h.Write([]byte{0})
		h.Write([]byte("local_gguf=" + localCheckpointDigest(cfg.Decide.Local.Server.ModelPath)))
	}
	lappi := "off"
	if l := cfg.Decide.Lappi; l != nil {
		lappi = "shadow"
		if l.Primary {
			lappi = "primary"
		}
		// Per-slot promotion is a new routing, so it gets a new id that names
		// the promoted set. The three old values above stay byte-identical, or
		// every cached reading would be discarded.
		if ps := l.PromotedSlots(); len(ps) > 0 && !l.Primary {
			lappi = "slots:" + strings.Join(ps, "+")
		}
	}
	// OpenRouter keeps the bare model, byte-identical with every cached id;
	// another provider's model is named with its provider.
	dm := cfg.Decide.OpenRouterModel
	if p := cfg.Decide.ProviderID(); p != config.DecisionOpenRouter {
		dm = p + ":" + cfg.Decide.DecisionModel()
	}
	return fmt.Sprintf("or=%s;llm=%s/%s;lappi=%s;ctx=%s", dm, cfg.LLM.Provider, cfg.LLM.EffectiveTriageModel(), lappi,
		hex.EncodeToString(h.Sum(nil))[:12])
}

// localCheckpointDigest returns a fast content digest for the GGUF checkpoint
// at modelPath so ReadCache keys change when a local checkpoint is updated.
// Files up to 4 MiB are hashed whole; larger files hash exact byte size plus
// the first 2 MiB (GGUF header/metadata/tensor index) and last 2 MiB.
func localCheckpointDigest(modelPath string) string {
	const fullLimit = 4 << 20
	const edgeBytes = 2 << 20
	if modelPath == "" {
		return "none"
	}
	f, err := os.Open(modelPath)
	if err != nil {
		return "missing:" + modelPath
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return "missing:" + modelPath
	}
	size := st.Size()
	h := sha256.New()
	var szBuf [8]byte
	binary.LittleEndian.PutUint64(szBuf[:], uint64(size))
	h.Write(szBuf[:])
	if size <= fullLimit {
		if _, err := io.Copy(h, f); err != nil {
			return "unreadable:" + modelPath
		}
	} else {
		if _, err := io.CopyN(h, f, edgeBytes); err != nil {
			return "unreadable:" + modelPath
		}
		if _, err := f.Seek(size-edgeBytes, io.SeekStart); err != nil {
			return "unreadable:" + modelPath
		}
		if _, err := io.CopyN(h, f, edgeBytes); err != nil {
			return "unreadable:" + modelPath
		}
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

// notesSpend is the notes' own daily cap, or nil when OpenRouter is not in use
// (triage spend is nil too, and notes are off). A cap that cannot be opened is
// an error, never an unmetered notes backend.
func notesSpend(stateDir string, cfg config.Config, triageSpend *decide.DailyCap) (*decide.DailyCap, error) {
	if triageSpend == nil {
		return nil, nil
	}
	c, err := decide.NewDailyCap(filepath.Join(stateDir, "budget", notesBudgetFile), cfg.Funnel.NotesCapUSD())
	if err != nil {
		return nil, fmt.Errorf("notes budget: %w", err)
	}
	return c, nil
}

// uncheckedCauses is a run's fail-open tally as the digest footer names it.
func uncheckedCauses(c pipeline.FailOpenCounts) []digest.Unchecked {
	return []digest.Unchecked{
		{Cause: "empty description", N: c.EmptyDescription},
		{Cause: "title unread", N: c.TitleUnread},
		{Cause: "location unreadable", N: c.LocationUnreadable},
		{Cause: "prescore failed", N: c.PrescoreFailed},
		{Cause: "other", N: c.Other},
	}
}
