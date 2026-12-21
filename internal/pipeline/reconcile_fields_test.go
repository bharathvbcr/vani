package pipeline

import (
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
)

// fieldsJob is a stored-shape posting with every display field set.
func fieldsJob(t *testing.T) posting.Posting {
	t.Helper()
	p := ghPost(t, "1", "Build the thing.")
	p.Location, p.Department = "US, CA, Santa Clara", "Engineering"
	p.URL, p.ApplyURL = "https://boards.greenhouse.io/acme/jobs/1", "https://boards.greenhouse.io/acme/jobs/1#app"
	p.PostedAt = t0.Add(-48 * time.Hour)
	return p
}

func reconcileFull(t *testing.T, l ledger.Ledger, at time.Time, ps ...posting.Posting) Summary {
	t.Helper()
	s, err := Reconcile(ctx, l, board, ps, at)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func reconcilePart(t *testing.T, l ledger.Ledger, at time.Time, ps ...posting.Posting) Summary {
	t.Helper()
	s, err := NewReconciler(l).ReconcilePartial(ctx, board, ps, at)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// Display-only field updates (Department, URL, ApplyURL, Company, or cosmetic
// location/title formatting that leaves triageInputsChanged false) refresh the
// stored posting in place while keeping its status and derived annotations,
// and the next run sees no change.
func TestFieldOnlyChangeRefreshesStoredPosting(t *testing.T) {
	l := openLedger(t)
	p := fieldsJob(t)
	digestedWith(t, l, p)
	p2 := p
	p2.Location = "Santa Clara, CA, US" // cosmetic formatting of US, CA, Santa Clara
	p2.Title = "Eng 1"                  // exact-synonym cosmetic formatting of Engineer 1
	p2.Department = "Silicon"
	p2.URL = "https://job-boards.greenhouse.io/acme/jobs/1"
	p2.ApplyURL = "https://job-boards.greenhouse.io/acme/jobs/1#app"
	p2.Company = "Acme Inc"
	p2.PostedAt = t0 // a drifted relative date must not move the stored one
	p2.SeenAt = t0.Add(time.Hour)
	s := reconcileFull(t, l, t0.Add(time.Hour), p2)
	r := rec(t, l, p.Key)
	if s.Refreshed != 1 || s.Unchanged != 0 || s.Changed != 0 || s.Rerendered != 0 || r.Status != posting.Digested {
		t.Fatalf("summary %+v status %s", s, r.Status)
	}
	keepsDerived(t, r)
	got := r.Posting
	if got.Location != p2.Location || got.Remote || got.Department != "Silicon" || got.URL != p2.URL ||
		got.ApplyURL != p2.ApplyURL || got.Company != "Acme Inc" || !got.PostedAt.Equal(p.PostedAt) || got.Title != p2.Title {
		t.Fatalf("stored posting %+v", got)
	}
	if s := reconcileFull(t, l, t0.Add(2*time.Hour), p2); s.Unchanged != 1 || s.Refreshed != 0 {
		t.Fatalf("second run: %+v", s)
	}
}

// A changed UpdatedAt, SeenAt, or already-set PostedAt alone writes nothing
// (they move on every re-save or relative-date drift).
func TestTitleAndTimestampOnlyChangesAreUnchanged(t *testing.T) {
	for name, edit := range map[string]func(*posting.Posting){
		"updated at": func(p *posting.Posting) { p.UpdatedAt = t0.Add(time.Hour) },
		"seen at":    func(p *posting.Posting) { p.SeenAt = t0.Add(time.Hour) },
		"posted at":  func(p *posting.Posting) { p.PostedAt = t0 },
	} {
		t.Run(name, func(t *testing.T) {
			l := openLedger(t)
			p := fieldsJob(t)
			digestedWith(t, l, p)
			before := rec(t, l, p.Key)
			p2 := p
			edit(&p2)
			s := reconcileFull(t, l, t0.Add(time.Hour), p2)
			after := rec(t, l, p.Key)
			if s.Unchanged != 1 || s.Refreshed != 0 || after.Posting.Title != p.Title || !after.LastEvent.Equal(before.LastEvent) {
				t.Fatalf("summary %+v, stored %+v", s, after.Posting)
			}
		})
	}
}

// A listing that leaves a field empty says nothing about it: the stored value
// stays, and a listing that differs only by such blanks is unchanged.
func TestEmptyListedFieldsNeverBlankStoredOnes(t *testing.T) {
	l := openLedger(t)
	p := fieldsJob(t)
	digestedWith(t, l, p)
	p2 := p
	p2.Location, p2.Department, p2.URL, p2.ApplyURL, p2.Company = "", " ", "", "", ""
	if s := reconcileFull(t, l, t0.Add(time.Hour), p2); s.Unchanged != 1 || s.Refreshed != 0 {
		t.Fatalf("blanks alone: %+v", s)
	}
	// Blanks beside a real display-only change: the change lands, the blanks do not.
	p2.Department = "Platform"
	s := reconcileFull(t, l, t0.Add(2*time.Hour), p2)
	got := rec(t, l, p.Key).Posting
	if s.Refreshed != 1 || got.Department != "Platform" || got.Location != p.Location ||
		got.URL != p.URL || got.ApplyURL != p.ApplyURL || got.Company != p.Company {
		t.Fatalf("summary %+v stored %+v", s, got)
	}
	// Blanks beside a triage-relevant change (Remote): invalidates triage, blanks still do not overwrite.
	p2.Remote = true
	s = reconcileFull(t, l, t0.Add(3*time.Hour), p2)
	r := rec(t, l, p.Key)
	if s.Changed != 1 || r.Status != posting.Live || !r.Posting.Remote || r.Posting.Location != p.Location ||
		r.Posting.URL != p.URL || r.Posting.ApplyURL != p.ApplyURL || r.Posting.Company != p.Company {
		t.Fatalf("summary %+v status %s stored %+v", s, r.Status, r.Posting)
	}
	forgotDerived(t, r)
}

// A full listing is the board's word on Remote, so true can become false; a
// partial one (a scraped page) can set it but never clear it. On a triaged
// record, a Remote change invalidates derived annotations and returns to Live.
func TestRemoteAuthority(t *testing.T) {
	l := openLedger(t)
	p := fieldsJob(t)
	p.Remote = true
	digestedWith(t, l, p)
	off := p
	off.Remote = false
	if s := reconcilePart(t, l, t0.Add(time.Hour), off); s.Unchanged != 1 || !rec(t, l, p.Key).Posting.Remote {
		t.Fatalf("partial listing cleared remote: %+v", s)
	}
	if s := reconcileFull(t, l, t0.Add(2*time.Hour), off); s.Changed != 1 || rec(t, l, p.Key).Posting.Remote || rec(t, l, p.Key).Status != posting.Live {
		t.Fatalf("full listing did not clear remote and invalidate: %+v status %s", s, rec(t, l, p.Key).Status)
	}
	forgotDerived(t, rec(t, l, p.Key))
	// Now Live with no derived annotations: partial listing sets Remote in place.
	if s := reconcilePart(t, l, t0.Add(3*time.Hour), p); s.Refreshed != 1 || !rec(t, l, p.Key).Posting.Remote {
		t.Fatalf("partial listing did not set remote: %+v", s)
	}
}

// A dropped posting is shown nowhere and gets no event; a posting listed
// twice in one run is folded once.
func TestRefreshSkipsDroppedAndRepeats(t *testing.T) {
	l := openLedger(t)
	p := fieldsJob(t)
	reconcileFull(t, l, t0, p)
	if err := l.Append(ctx, ledger.Event{V: 1, At: t0, Key: p.Key, Status: posting.Dropped, Reason: "drop"}); err != nil {
		t.Fatal(err)
	}
	p2 := p
	p2.Location = "Elsewhere"
	if s := reconcileFull(t, l, t0.Add(time.Hour), p2); s.Unchanged != 1 || rec(t, l, p.Key).Posting.Location != p.Location {
		t.Fatalf("dropped posting refreshed: %+v", s)
	}

	l = openLedger(t)
	digestedWith(t, l, p)
	p3 := p
	p3.Location = "Third"
	s := reconcileFull(t, l, t0.Add(time.Hour), p2, p3)
	if s.Changed != 1 || rec(t, l, p.Key).Posting.Location != "Elsewhere" || rec(t, l, p.Key).Status != posting.Live {
		t.Fatalf("repeat in one run: %+v %q %s", s, rec(t, l, p.Key).Posting.Location, rec(t, l, p.Key).Status)
	}
}

// A user-marked (protected) record refreshes display fields in place and
// invalidates stale triage on semantic location changes like any other:
// protection only spares it demotion to Duplicate and exclusion drops.
func TestProtectedRecordIsRefreshed(t *testing.T) {
	l := openLedger(t)
	p := fieldsJob(t)
	digestedWith(t, l, p)
	rc := NewReconciler(l)
	rc.Protect(func(posting.Key) bool { return true })
	p2 := p
	p2.Department = "Platform"
	s, err := rc.Reconcile(ctx, board, []posting.Posting{p2}, t0.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if r := rec(t, l, p.Key); s.Refreshed != 1 || r.Status != posting.Digested || r.Posting.Department != p2.Department {
		t.Fatalf("summary %+v record %s %q", s, r.Status, r.Posting.Department)
	}
	p3 := p2
	p3.Location = "US, CA, Remote"
	s, err = rc.Reconcile(ctx, board, []posting.Posting{p3}, t0.Add(2*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if r := rec(t, l, p.Key); s.Changed != 1 || r.Status != posting.Live || r.Posting.Location != p3.Location {
		t.Fatalf("summary %+v record %s %q", s, r.Status, r.Posting.Location)
	}
	forgotDerived(t, rec(t, l, p.Key))
}

// The same-content paths that store the listed posting (re-rendered,
// reappeared after a miss or death, re-dated) keep stored values the listing
// left empty and never move a stored posted date.
func TestSameContentPathsKeepStoredFields(t *testing.T) {
	blanked := func(p posting.Posting) posting.Posting {
		p.Location, p.Department, p.URL, p.ApplyURL, p.Company = "", "", "", "", ""
		p.PostedAt = t0
		return p
	}
	check := func(t *testing.T, l ledger.Ledger, p posting.Posting) {
		t.Helper()
		got := rec(t, l, p.Key).Posting
		if got.Location != p.Location || got.Department != p.Department || got.URL != p.URL ||
			got.ApplyURL != p.ApplyURL || got.Company != p.Company || !got.PostedAt.Equal(p.PostedAt) {
			t.Fatalf("stored %+v, want fields of %+v", got, p)
		}
	}
	t.Run("re-rendered", func(t *testing.T) {
		l := openLedger(t)
		p := fieldsJob(t)
		digestedWith(t, l, p)
		p2 := blanked(p)
		p2.Description = "Pay range: USD 1 – 2 per year\n\n" + p.Description
		if s := reconcileFull(t, l, t0.Add(time.Hour), p2); s.Rerendered != 1 {
			t.Fatalf("%+v", s)
		}
		check(t, l, p)
	})
	t.Run("reappeared after a miss", func(t *testing.T) {
		l := openLedger(t)
		p := fieldsJob(t)
		digestedWith(t, l, p)
		reconcileFull(t, l, t0.Add(time.Hour))
		if s := reconcileFull(t, l, t0.Add(2*time.Hour), blanked(p)); s.Reappeared != 1 {
			t.Fatalf("%+v", s)
		}
		check(t, l, p)
	})
	t.Run("reappeared after death", func(t *testing.T) {
		l := openLedger(t)
		p := fieldsJob(t)
		digestedWith(t, l, p)
		reconcileFull(t, l, t0.Add(time.Hour))
		reconcileFull(t, l, t0.Add(21*time.Hour))
		if r := rec(t, l, p.Key); r.Status != posting.Dead {
			t.Fatalf("not dead: %s", r.Status)
		}
		if s := reconcileFull(t, l, t0.Add(22*time.Hour), blanked(p)); s.Reappeared != 1 {
			t.Fatalf("%+v", s)
		}
		check(t, l, p)
	})
	t.Run("re-dated", func(t *testing.T) {
		l := openLedger(t)
		p := fieldsJob(t)
		p.PostedAt = time.Time{}
		digestedWith(t, l, p)
		p2 := blanked(p)
		p2.Department = "Platform"
		if s := reconcileFull(t, l, t0.Add(time.Hour), p2); s.Redated != 1 {
			t.Fatalf("%+v", s)
		}
		got := rec(t, l, p.Key).Posting
		if !got.PostedAt.Equal(t0) || got.Department != "Platform" || got.Location != p.Location || got.URL != p.URL || got.Company != p.Company {
			t.Fatalf("stored %+v", got)
		}
	})
}

// Triage-relevant changes (semantic Location, Remote, role Title, or title
// work-mode tag) on a non-dropped triaged posting invalidate derived
// annotations and return the posting to Live, storing the updated fields.
func TestTriageRelevantRefreshInvalidatesToLive(t *testing.T) {
	cases := []struct {
		name string
		edit func(*posting.Posting)
		want func(t *testing.T, got posting.Posting)
	}{
		{
			name: "remote to onsite",
			edit: func(p *posting.Posting) { p.Location = "Austin, TX"; p.Remote = false },
			want: func(t *testing.T, got posting.Posting) {
				if got.Location != "Austin, TX" || got.Remote {
					t.Fatalf("got %+v", got)
				}
			},
		},
		{
			name: "remote flag flipped true",
			edit: func(p *posting.Posting) { p.Remote = true },
			want: func(t *testing.T, got posting.Posting) {
				if !got.Remote {
					t.Fatalf("got %+v", got)
				}
			},
		},
		{
			name: "title seniority changed",
			edit: func(p *posting.Posting) { p.Title = "Staff Software Engineer" },
			want: func(t *testing.T, got posting.Posting) {
				if got.Title != "Staff Software Engineer" {
					t.Fatalf("got %+v", got)
				}
			},
		},
		{
			name: "title work-mode tag changed",
			edit: func(p *posting.Posting) { p.Title = "Engineer 1 (Remote)" },
			want: func(t *testing.T, got posting.Posting) {
				if got.Title != "Engineer 1 (Remote)" {
					t.Fatalf("got %+v", got)
				}
			},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			l := openLedger(t)
			p := fieldsJob(t)
			digestedWith(t, l, p)
			p2 := p
			c.edit(&p2)
			s := reconcileFull(t, l, t0.Add(time.Hour), p2)
			r := rec(t, l, p.Key)
			if s.Changed != 1 || s.Refreshed != 0 || r.Status != posting.Live {
				t.Fatalf("summary %+v status %s, want Changed=1 Live", s, r.Status)
			}
			forgotDerived(t, r)
			c.want(t, r.Posting)
			// Next run with same fields is unchanged.
			if s2 := reconcileFull(t, l, t0.Add(2*time.Hour), p2); s2.Unchanged != 1 {
				t.Fatalf("second run: %+v", s2)
			}
		})
	}
}

// Same-content reappeared (after Dead or MissedRuns), restore (non-dropped
// evicted body), re-rendered, and re-dated events that also carry a
// triage-relevant Title, Location, or Remote change invalidate stale triage
// and reset to Live, clearing miss marks and DiedFromKey.
func TestSameContentBranchesInvalidateOnTriageInputChange(t *testing.T) {
	t.Run("reappeared after death", func(t *testing.T) {
		l := openLedger(t)
		p := fieldsJob(t)
		digestedWith(t, l, p)
		reconcileFull(t, l, t0.Add(time.Hour))
		reconcileFull(t, l, t0.Add(21*time.Hour))
		if r := rec(t, l, p.Key); r.Status != posting.Dead {
			t.Fatalf("not dead: %s", r.Status)
		}
		p2 := p
		p2.Location = "Austin, TX"
		s := reconcileFull(t, l, t0.Add(22*time.Hour), p2)
		r := rec(t, l, p.Key)
		if s.Changed != 1 || r.Status != posting.Live || r.MissedRuns != 0 || r.Annotations[DiedFromKey] != "" || r.Posting.Location != "Austin, TX" {
			t.Fatalf("summary %+v rec %+v", s, r)
		}
		forgotDerived(t, r)
	})

	t.Run("reappeared after miss", func(t *testing.T) {
		l := openLedger(t)
		p := fieldsJob(t)
		digestedWith(t, l, p)
		reconcileFull(t, l, t0.Add(time.Hour))
		if r := rec(t, l, p.Key); r.MissedRuns == 0 {
			t.Fatalf("expected missed run")
		}
		p2 := p
		p2.Title = "Principal Engineer"
		s := reconcileFull(t, l, t0.Add(2*time.Hour), p2)
		r := rec(t, l, p.Key)
		if s.Changed != 1 || r.Status != posting.Live || r.MissedRuns != 0 || r.Posting.Title != "Principal Engineer" {
			t.Fatalf("summary %+v rec %+v", s, r)
		}
		forgotDerived(t, r)
	})

	t.Run("re-rendered", func(t *testing.T) {
		l := openLedger(t)
		p := fieldsJob(t)
		digestedWith(t, l, p)
		p2 := p
		p2.Description = "Pay range: USD 1 – 2 per year\n\n" + p.Description
		p2.Remote = true
		s := reconcileFull(t, l, t0.Add(time.Hour), p2)
		r := rec(t, l, p.Key)
		if s.Changed != 1 || r.Status != posting.Live || !r.Posting.Remote || r.Annotations[DescHashKey] != p2.DescriptionHash() {
			t.Fatalf("summary %+v rec %+v", s, r)
		}
		forgotDerived(t, r)
	})

	t.Run("re-dated", func(t *testing.T) {
		l := openLedger(t)
		p := fieldsJob(t)
		p.PostedAt = time.Time{}
		digestedWith(t, l, p)
		p2 := p
		p2.PostedAt = t0
		p2.Location = "US, CA, Remote"
		s := reconcileFull(t, l, t0.Add(time.Hour), p2)
		r := rec(t, l, p.Key)
		if s.Changed != 1 || r.Status != posting.Live || !r.Posting.PostedAt.Equal(t0) || r.Posting.Location != "US, CA, Remote" {
			t.Fatalf("summary %+v rec %+v", s, r)
		}
		forgotDerived(t, r)
	})

	t.Run("restore evicted non-dropped", func(t *testing.T) {
		l := openLedger(t)
		p := fieldsJob(t)
		digestedWith(t, l, p)
		evicted := &evictOnceLedger{Ledger: l, key: p.Key}
		p2 := p
		p2.Location = "New York, NY"
		s := reconcileFull(t, evicted, t0.Add(time.Hour), p2)
		r := rec(t, l, p.Key)
		if s.Changed != 1 || r.Status != posting.Live || r.Posting.Location != "New York, NY" || r.Posting.Description != p.Description {
			t.Fatalf("summary %+v rec %+v", s, r)
		}
		forgotDerived(t, r)
	})
}

type evictOnceLedger struct {
	ledger.Ledger
	key     posting.Key
	evicted bool
}

func (e *evictOnceLedger) Get(k posting.Key) (ledger.Record, bool) {
	r, ok := e.Ledger.Get(k)
	if ok && k == e.key && !e.evicted {
		e.evicted = true
		r.BodyEvicted = true
		r.Posting.Description = ""
	}
	return r, ok
}
