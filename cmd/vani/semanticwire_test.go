package main

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
)

func makeDupWarmRec(key posting.Key, status posting.Status, firstSeen time.Time) ledger.Record {
	return ledger.Record{
		Key:       key,
		Status:    status,
		FirstSeen: firstSeen,
		Posting: posting.Posting{
			Key:         key,
			ATS:         key.ATS(),
			Company:     "Acme",
			Title:       "Backend Engineer",
			Description: "Build distributed systems in Go.",
		},
	}
}

func extractDocKeys(recs []ledger.Record) []string {
	docs := dupWarmDocs(recs)
	keys := make([]string, len(docs))
	for i, d := range docs {
		keys[i] = d.Key
	}
	return keys
}

func TestDupWarmDocsOrderAndPartitioning(t *testing.T) {
	t0 := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

	empOld, err := posting.GreenhouseKey("acme", "emp-old")
	if err != nil {
		t.Fatal(err)
	}
	empNew, err := posting.GreenhouseKey("acme", "emp-new")
	if err != nil {
		t.Fatal(err)
	}
	empMid, err := posting.GreenhouseKey("acme", "emp-mid")
	if err != nil {
		t.Fatal(err)
	}
	boardOld := posting.Key("dc:apex:board-old")
	boardNewest := posting.Key("dc:apex:board-newest")
	boardMid := posting.Key("dc:apex:board-mid")

	// Board posting has the newest timestamp overall, but open employer
	// postings must still be partitioned ahead of digested board postings.
	recs := []ledger.Record{
		makeDupWarmRec(boardOld, posting.Digested, t0),
		makeDupWarmRec(empOld, posting.Discovered, t0.Add(time.Hour)),
		makeDupWarmRec(boardNewest, posting.Digested, t0.Add(10*time.Hour)),
		makeDupWarmRec(empNew, posting.Digested, t0.Add(3*time.Hour)),
		makeDupWarmRec(boardMid, posting.Digested, t0.Add(5*time.Hour)),
		makeDupWarmRec(empMid, posting.Scored, t0.Add(2*time.Hour)),
	}

	got := extractDocKeys(recs)
	want := []string{
		string(empNew),
		string(empMid),
		string(empOld),
		string(boardNewest),
		string(boardMid),
		string(boardOld),
	}
	if !slices.Equal(got, want) {
		t.Fatalf("dupWarmDocs order:\n got: %v\nwant: %v", got, want)
	}
}

func TestDupWarmDocsEqualTimestampStabilityAndTimeZones(t *testing.T) {
	utc := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	plus5 := utc.In(time.FixedZone("UTC+5", 5*3600))
	minus7 := utc.In(time.FixedZone("UTC-7", -7*3600))
	newer := utc.Add(time.Minute)
	older := utc.Add(-time.Minute)

	empA, _ := posting.GreenhouseKey("acme", "a")
	empB, _ := posting.GreenhouseKey("acme", "b")
	empC, _ := posting.GreenhouseKey("acme", "c")
	empNewer, _ := posting.GreenhouseKey("acme", "d-newer")
	empOlder, _ := posting.GreenhouseKey("acme", "e-older")

	boardA := posting.Key("dc:apex:a")
	boardB := posting.Key("dc:apex:b")
	boardC := posting.Key("dc:apex:c")

	recs := []ledger.Record{
		makeDupWarmRec(empOlder, posting.Digested, older),
		makeDupWarmRec(empA, posting.Digested, utc),
		makeDupWarmRec(empB, posting.Digested, plus5),
		makeDupWarmRec(empC, posting.Digested, minus7),
		makeDupWarmRec(empNewer, posting.Digested, newer),
		makeDupWarmRec(boardA, posting.Digested, minus7),
		makeDupWarmRec(boardB, posting.Digested, utc),
		makeDupWarmRec(boardC, posting.Digested, plus5),
	}

	got := extractDocKeys(recs)
	want := []string{
		string(empNewer),
		string(empA),
		string(empB),
		string(empC),
		string(empOlder),
		string(boardA),
		string(boardB),
		string(boardC),
	}
	if !slices.Equal(got, want) {
		t.Fatalf("dupWarmDocs stability across time zones:\n got: %v\nwant: %v", got, want)
	}
}

func TestDupWarmDocsZeroTimestamps(t *testing.T) {
	t0 := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

	empZero1, _ := posting.GreenhouseKey("acme", "z1")
	empZero2, _ := posting.GreenhouseKey("acme", "z2")
	empSet, _ := posting.GreenhouseKey("acme", "set")
	boardZero1 := posting.Key("dc:apex:z1")
	boardZero2 := posting.Key("dc:apex:z2")
	boardSet := posting.Key("dc:apex:set")

	recs := []ledger.Record{
		makeDupWarmRec(empZero1, posting.Discovered, time.Time{}),
		makeDupWarmRec(empZero2, posting.Discovered, time.Time{}),
		makeDupWarmRec(empSet, posting.Discovered, t0),
		makeDupWarmRec(boardZero1, posting.Digested, time.Time{}),
		makeDupWarmRec(boardSet, posting.Digested, t0),
		makeDupWarmRec(boardZero2, posting.Digested, time.Time{}),
	}

	got := extractDocKeys(recs)
	want := []string{
		string(empSet),
		string(empZero1),
		string(empZero2),
		string(boardSet),
		string(boardZero1),
		string(boardZero2),
	}
	if !slices.Equal(got, want) {
		t.Fatalf("dupWarmDocs zero timestamps:\n got: %v\nwant: %v", got, want)
	}
}

func TestDupWarmDocsFilteringAndEdgeCases(t *testing.T) {
	t0 := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

	t.Run("nil and empty inputs", func(t *testing.T) {
		if docs := dupWarmDocs(nil); len(docs) != 0 {
			t.Fatalf("dupWarmDocs(nil) len = %d, want 0", len(docs))
		}
		if docs := dupWarmDocs([]ledger.Record{}); len(docs) != 0 {
			t.Fatalf("dupWarmDocs(empty) len = %d, want 0", len(docs))
		}
	})

	t.Run("single element", func(t *testing.T) {
		k, _ := posting.GreenhouseKey("acme", "only")
		docs := dupWarmDocs([]ledger.Record{makeDupWarmRec(k, posting.Discovered, t0)})
		if len(docs) != 1 || docs[0].Key != string(k) {
			t.Fatalf("dupWarmDocs(single) = %+v, want [%s]", docs, k)
		}
	})

	t.Run("all records filtered out", func(t *testing.T) {
		k1, _ := posting.GreenhouseKey("acme", "evicted")
		evicted := makeDupWarmRec(k1, posting.Discovered, t0)
		evicted.BodyEvicted = true

		k2, _ := posting.GreenhouseKey("acme", "no-company")
		noCompany := makeDupWarmRec(k2, posting.Discovered, t0)
		noCompany.Posting.Company = ""

		k3, _ := posting.GreenhouseKey("acme", "no-title")
		noTitle := makeDupWarmRec(k3, posting.Discovered, t0)
		noTitle.Posting.Title = ""

		k4, _ := posting.GreenhouseKey("acme", "dead")
		k5, _ := posting.GreenhouseKey("acme", "dropped")
		k6, _ := posting.GreenhouseKey("acme", "dup")
		boardDiscovered := posting.Key("dc:apex:discovered")

		recs := []ledger.Record{
			evicted,
			noCompany,
			noTitle,
			makeDupWarmRec(k4, posting.Dead, t0),
			makeDupWarmRec(k5, posting.Dropped, t0),
			makeDupWarmRec(k6, posting.Duplicate, t0),
			makeDupWarmRec(boardDiscovered, posting.Discovered, t0),
		}
		if docs := dupWarmDocs(recs); len(docs) != 0 {
			t.Fatalf("dupWarmDocs(all filtered) len = %d, want 0", len(docs))
		}
	})
}

func BenchmarkDupWarmDocs(b *testing.B) {
	const (
		openEmployerCount  = 30900
		digestedBoardCount = 7970
	)
	rng := rand.New(rand.NewPCG(42, 99))
	base := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)

	recs := make([]ledger.Record, 0, openEmployerCount+digestedBoardCount)
	for i := range openEmployerCount {
		k := posting.Key(fmt.Sprintf("gh:acme:%06d", i))
		ts := base.Add(time.Duration(rng.IntN(365*24)) * time.Hour)
		recs = append(recs, makeDupWarmRec(k, posting.Discovered, ts))
	}
	for i := range digestedBoardCount {
		k := posting.Key(fmt.Sprintf("dc:apex:%06d", i))
		ts := base.Add(time.Duration(rng.IntN(365*24)) * time.Hour)
		recs = append(recs, makeDupWarmRec(k, posting.Digested, ts))
	}

	b.ResetTimer()
	for b.Loop() {
		docs := dupWarmDocs(recs)
		if len(docs) != openEmployerCount+digestedBoardCount {
			b.Fatalf("len(docs) = %d, want %d", len(docs), openEmployerCount+digestedBoardCount)
		}
	}
}
