package selffake

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

const prefix = "selffake-test-"

func TestMain(m *testing.M) {
	if role, ok := Role(prefix); ok {
		os.Stdout.WriteString("played " + role)
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func TestProgramPlaysTheRoleInItsName(t *testing.T) {
	p := Program(t, t.TempDir(), prefix, "echo")
	out, err := exec.Command(p).Output()
	if err != nil || string(out) != "played echo" {
		t.Fatalf("out %q, err %v", out, err)
	}
	if _, ok := Role(prefix); ok {
		t.Fatal("the test process itself has a role")
	}
	if strings.Contains(p, "\n") {
		t.Fatal("bad path")
	}
	if _, err := os.Stat(p); err != nil {
		t.Fatal(err)
	}
}
