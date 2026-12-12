package srcutil

import (
	"context"
	"testing"
	"time"
)

func TestRateFamily(t *testing.T) {
	for host, want := range map[string]string{
		"nvidia.wd5.myworkdayjobs.com":     "Workday",
		"Postman.WD108.MyWorkdayJobs.com.": "Workday",
		"wd1.myworkdaysite.com":            "Workday",
		"jpmc.fa.oraclecloud.com":          "Oracle HCM",
		"eeho.fa.us2.OracleCloud.com.":     "Oracle HCM",
		"nvidia.eightfold.ai":              "Eightfold",
		"Acme.Eightfold.AI.":               "Eightfold",
		"acme.avature.net":                 "Avature",
		"syrve.recruitee.com":              "Recruitee",
		"sortitt.bamboohr.com":             "BambooHR",
		"myworkdayjobs.com":                "", // the edge itself names no tenant
		"oraclecloud.com":                  "",
		"eightfold.ai":                     "",
		"avature.net":                      "",
		"recruitee.com":                    "",
		"bamboohr.com":                     "",
		"evilmyworkdayjobs.com":            "", // a suffix, not a label boundary
		"evileightfold.ai":                 "",
		"evilbamboohr.com":                 "",
		"boards-api.greenhouse.io":         "",
		"":                                 "",
	} {
		if got := RateFamily(host); got != want {
			t.Errorf("RateFamily(%q) = %q, want %q", host, got, want)
		}
	}
}

// A family's budget is shared by every board that draws on it and charged to
// the run as well; once it is spent the family's waits are refused while the
// run still covers other hosts' waits.
func TestSharedRetryBudgetBoundsAFamilyInsideTheRun(t *testing.T) {
	run := WithRunRetryBudget(context.Background(), 10*time.Second)
	fam := NewSharedRetryBudget(run, 3*time.Second, "Workday family")
	a := WithRetryBudget(fam.With(run), 2*time.Second)
	b := WithRetryBudget(fam.With(run), 2*time.Second)
	if ok, _ := spend(a, 2*time.Second); !ok {
		t.Fatal("board a could not spend inside every budget")
	}
	if ok, spent := spend(b, 2*time.Second); ok || spent != "Workday family" {
		t.Fatalf("board b spent past the family's budget (ok %v, spent %q)", ok, spent)
	}
	if ok, _ := spend(b, time.Second); !ok {
		t.Fatal("board b could not spend what the family had left")
	}
	if left, _ := RunRetryBudgetLeft(a); left != 7*time.Second {
		t.Fatalf("run left %s, want 7s: family waits are charged to the run", left)
	}
	other := WithRetryBudget(run, 5*time.Second)
	if ok, _ := spend(other, 5*time.Second); !ok {
		t.Fatal("a host outside the family was refused although the run could pay")
	}
	if (*SharedRetryBudget)(nil).With(run) != run {
		t.Fatal("a nil family budget changed the context")
	}
}
