package main

import (
	"time"

	"github.com/bharathvbcr/Vani/internal/pipeline"
)

// The run record and the live progress as vani writes them under state/runs
// (cmd/vani/runrecord.go, runprogress.go). They are redeclared because a main
// package cannot be imported; TestSeedIsReadByVani runs the real reader over
// what these write.

type runRecord struct {
	V            int                     `json:"v"`
	ID           string                  `json:"id"`
	PID          int                     `json:"pid"`
	StartedAt    time.Time               `json:"started_at"`
	FinishedAt   time.Time               `json:"finished_at,omitzero"`
	Outcome      string                  `json:"outcome"`
	Trigger      string                  `json:"trigger,omitempty"`
	Options      *runOptions             `json:"options,omitempty"`
	Log          string                  `json:"log,omitempty"`
	Stage        string                  `json:"stage,omitempty"`
	Error        string                  `json:"error,omitempty"`
	DigestRoles  *int                    `json:"digest_roles,omitempty"`
	CountsBefore map[string]int          `json:"counts_before,omitempty"`
	CountsAfter  map[string]int          `json:"counts_after,omitempty"`
	Boards       *boardsReport           `json:"boards,omitempty"`
	Advance      *pipeline.AdvanceReport `json:"advance,omitempty"`
	NearDup      *nearDup                `json:"near_dup,omitempty"`
	Exclusions   *exclusions             `json:"exclusions,omitempty"`
}

type nearDup struct {
	Records  int `json:"records,omitzero"`
	Examined int `json:"examined,omitzero"`
}

type exclusions struct {
	Dropped int `json:"dropped,omitzero"`
}

type boardsReport struct {
	Configured  int           `json:"configured"`
	Read        int           `json:"read"`
	Failed      int           `json:"failed"`
	RateLimited int           `json:"rate_limited,omitzero"`
	Skipped     int           `json:"skipped"`
	Listed      int           `json:"listed"`
	Added       *int          `json:"added,omitempty"`
	Items       []boardReport `json:"items"`
}

type boardReport struct {
	ATS       string     `json:"ats"`
	Token     string     `json:"token"`
	Company   string     `json:"company,omitempty"`
	Outcome   string     `json:"outcome"`
	Listed    *int       `json:"listed,omitempty"`
	Reconcile *reconcile `json:"reconcile,omitempty"`
	Error     string     `json:"error,omitempty"`
}

type reconcile struct {
	New       int `json:"new,omitzero"`
	Unchanged int `json:"unchanged,omitzero"`
	Dead      int `json:"dead,omitzero"`
	Open      int `json:"open,omitzero"`
}

type runOptions struct {
	Advance   int      `json:"advance,omitzero"`
	Workers   int      `json:"workers,omitzero"`
	Boards    []string `json:"boards,omitempty"`
	Companies []string `json:"companies,omitempty"`
	States    []string `json:"states,omitempty"`
	Areas     []string `json:"areas,omitempty"`
	Remote    bool     `json:"remote,omitzero"`
	OrRemote  bool     `json:"or_remote,omitzero"`
	ListOnly  bool     `json:"list_only,omitzero"`
	NoDigest  bool     `json:"no_digest,omitzero"`
	USFirst   bool     `json:"us_first,omitzero"`
}

type runProgress struct {
	V           int       `json:"v"`
	PID         int       `json:"pid"`
	ID          string    `json:"id"`
	At          time.Time `json:"updated_at"`
	Stage       string    `json:"stage"`
	Phase       string    `json:"phase,omitempty"`
	Index       int       `json:"index,omitzero"`
	Total       int       `json:"total,omitzero"`
	Done        int       `json:"done,omitzero"`
	Read        int       `json:"read,omitzero"`
	Failed      int       `json:"failed,omitzero"`
	RateLimited int       `json:"rate_limited,omitzero"`
	Skipped     int       `json:"skipped,omitzero"`
	Listed      int       `json:"listed,omitzero"`
	Added       *int      `json:"added,omitempty"`
	ATS         string    `json:"ats,omitempty"`
	Token       string    `json:"token,omitempty"`
	Company     string    `json:"company,omitempty"`
	Outcome     string    `json:"outcome,omitempty"`
	InFlight    int       `json:"in_flight,omitzero"`
	Attempted   int       `json:"attempted,omitzero"`
	Limit       int       `json:"limit,omitzero"`
	Eligible    int       `json:"eligible,omitzero"`
	Workers     int       `json:"workers,omitzero"`
}
