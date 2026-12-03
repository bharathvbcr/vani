package rkbexec

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/testutil/selffake"
)

// fakePrefix starts the name of a copy of the test binary that plays a child
// process (selffake), so the runner is tested without /bin/sh and friends.
const fakePrefix = "rkbexec-fake-"

func TestMain(m *testing.M) {
	if role, ok := selffake.Role(fakePrefix); ok {
		playFake(role)
		return
	}
	os.Exit(m.Run())
}

func playFake(role string) {
	switch role {
	case "streams": // out on stdout, err on stderr, exit 3
		fmt.Println("out")
		fmt.Fprintln(os.Stderr, "err")
		os.Exit(3)
	case "exit0":
		os.Exit(0)
	case "env": // the environment it was given, one variable a line
		fmt.Println(strings.Join(os.Environ(), "\n"))
		os.Exit(0)
	case "sleep":
		time.Sleep(30 * time.Second)
		os.Exit(0)
	case "yes": // stdout without end
		line := []byte(strings.Repeat("y\n", 4096))
		for {
			if _, err := os.Stdout.Write(line); err != nil {
				os.Exit(1)
			}
		}
	}
	os.Exit(2)
}

func fake(t *testing.T, role string) string {
	t.Helper()
	return selffake.Program(t, t.TempDir(), fakePrefix, role)
}
