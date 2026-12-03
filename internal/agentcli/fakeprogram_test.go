package agentcli

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/testutil/selffake"
)

// fakePrefix starts the file name of a copy of this test binary that plays a
// CLI instead of running tests. runProcess passes the child only the
// environment it is given, so the part is chosen by the program's own name.
const fakePrefix = "agentcli-fake-"

func TestMain(m *testing.M) {
	if role, ok := selffake.Role(fakePrefix); ok {
		os.Exit(playFake(role))
	}
	os.Exit(m.Run())
}

// playFake is the fake CLI's whole run.
//   - slow: starts a child that holds stdout and stderr open, writes the
//     child's pid to child.pid in its folder, then sleeps; both outlive any
//     test timeout unless the group is killed.
//   - loud: prints 5,000,000 bytes, past MaxOutputBytes.
//   - echo: prints $FOO|$ANTHROPIC_API_KEY| and then its stdin.
func playFake(role string) int {
	switch role {
	case "slow":
		if len(os.Args) > 1 && os.Args[1] == "child" {
			time.Sleep(30 * time.Second)
			return 0
		}
		child := exec.Command(os.Args[0], "child")
		child.Stdout, child.Stderr = os.Stdout, os.Stderr
		if err := child.Start(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		// Written whole, then renamed, so a reader never sees half a pid.
		if err := os.WriteFile("child.pid.tmp", []byte(strconv.Itoa(child.Process.Pid)), 0o600); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		if err := os.Rename("child.pid.tmp", "child.pid"); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		time.Sleep(30 * time.Second)
		return 0
	case "loud":
		_, _ = io.Copy(os.Stdout, io.LimitReader(zeros{}, 5_000_000))
		return 0
	case "echo":
		fmt.Printf("%s|%s|", os.Getenv("FOO"), os.Getenv("ANTHROPIC_API_KEY"))
		_, _ = io.Copy(os.Stdout, os.Stdin)
		return 0
	}
	fmt.Fprintf(os.Stderr, "unknown fake %q\n", role)
	return 2
}

type zeros struct{}

func (zeros) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

// fakeProgram is a copy of this test binary that plays role.
func fakeProgram(t *testing.T, role string) string {
	t.Helper()
	return selffake.Program(t, t.TempDir(), fakePrefix, role)
}
