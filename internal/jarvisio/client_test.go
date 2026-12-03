package jarvisio

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/exefile"
)

var fakePath string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "fakejarvis")
	if err != nil {
		panic(err)
	}
	fakePath = filepath.Join(dir, exefile.Name("jarvis"))
	build := exec.Command("go", "build", "-o", fakePath, "./testdata/fake")
	if out, err := build.CombinedOutput(); err != nil {
		os.RemoveAll(dir)
		panic("build fake jarvis: " + err.Error() + "\n" + string(out))
	}
	// Run the fresh binary once (no stdin, so it exits at once): the first
	// start of a new executable on Windows took seconds, which the attack
	// tests' 2 s call bounds read as a serve that never answered.
	warm, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	_ = exec.CommandContext(warm, fakePath, "--root", dir).Run()
	cancel()
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

func client(t *testing.T, mode string) Client {
	t.Helper()
	if fakePath == "" {
		t.Fatal("fake jarvis was not built")
	}
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "fake-mode"), []byte(mode), 0o600); err != nil {
		t.Fatal(err)
	}
	return Client{Binary: fakePath, Root: root, Timeout: 3 * time.Second}
}

func TestPutThenListKeysFailsWhenTheBankIsMissing(t *testing.T) {
	c := client(t, "bank-missing")
	const secret = "contact-secret-example-9f3a"
	if err := c.Put(context.Background(), "email", secret); err != nil {
		t.Fatal(err)
	}
	keys, err := c.List(context.Background())
	if !BankMissing(err) {
		t.Fatalf("list = %v, %v; a missing bank must not look like an empty catalog", keys, err)
	}
	if keys != nil {
		t.Fatalf("list returned keys on failure: %v", keys)
	}
	if strings.Contains(err.Error(), secret) {
		t.Fatal("list error contains the stored value")
	}
	text, err := c.Get(context.Background(), "email")
	if !BankMissing(err) || text != "" {
		t.Fatalf("get = %q, %v", text, err)
	}
}

func TestServeDownIsNotAnEmptyCatalog(t *testing.T) {
	c := client(t, "ok")
	c.Binary = filepath.Join(t.TempDir(), "missing-jarvis")
	keys, err := c.List(context.Background())
	if !Unavailable(err) || keys != nil {
		t.Fatalf("list = %v, %v", keys, err)
	}
	if err := c.Put(context.Background(), "email", "x"); err == nil || !Unavailable(err) {
		t.Fatalf("put = %v", err)
	}
}

func TestServeThatExitsIsUnavailable(t *testing.T) {
	c := client(t, "down")
	keys, err := c.List(context.Background())
	if !Unavailable(err) || keys != nil {
		t.Fatalf("list = %v, %v", keys, err)
	}
}

func TestBadRequestIsNotStored(t *testing.T) {
	c := client(t, "bad-request")
	err := c.Put(context.Background(), "email", "x")
	var je *Error
	if err == nil || !errorsAs(err, &je) || je.Code != CodeBadRequest {
		t.Fatalf("put = %v", err)
	}
}

func TestRefusedInputDoesNotEchoTheValue(t *testing.T) {
	c := client(t, "echo-secret")
	const secret = "contact-secret-example-9f3a"
	err := c.Put(context.Background(), "email", secret)
	if err == nil || strings.Contains(err.Error(), secret) {
		t.Fatalf("error echoes the value: %v", err)
	}
	var je *Error
	if !errorsAs(err, &je) || je.Code != CodeJarvis {
		t.Fatalf("code = %v", err)
	}
}

func TestListAndGetRoundTrip(t *testing.T) {
	c := client(t, "ok")
	keys, err := c.List(context.Background())
	if err != nil || len(keys) != 1 || keys[0] != "email" {
		t.Fatalf("list = %v, %v", keys, err)
	}
	text, err := c.Get(context.Background(), "email")
	if err != nil || text != "stored-example" {
		t.Fatalf("get = %q, %v", text, err)
	}
}

// A serve exits as soon as its stdin closes, right after writing its replies.
// Those replies must survive the exit: reaping the process closed the stdout
// pipe under the reader, and one call in a few dozen read as "did not answer".
func TestRepliesWrittenJustBeforeExitAreNotLost(t *testing.T) {
	c := client(t, "ok")
	c.Timeout = 20 * time.Second
	for i := range 200 {
		keys, err := c.List(context.Background())
		if err != nil || len(keys) != 1 || keys[0] != "email" {
			t.Fatalf("call %d: list = %v, %v", i, keys, err)
		}
	}
}

func TestTimeoutDoesNotLookLikeAnEmptyList(t *testing.T) {
	c := client(t, "sleep")
	c.Timeout = 200 * time.Millisecond
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	keys, err := c.List(ctx)
	if err == nil || keys != nil || BankMissing(err) {
		t.Fatalf("silent serve list = %v, %v", keys, err)
	}
}

func errorsAs(err error, target **Error) bool {
	return errors.As(err, target)
}

// floodJarvis is a jarvis stand-in that floods stderr with n bytes (before or
// after its replies) and then answers hello and the call.
func floodJarvis(t *testing.T, n int, floodFirst bool) Client {
	t.Helper()
	mode := fmt.Sprintf("flood %d", n)
	if floodFirst {
		mode += " first"
	}
	c := client(t, mode)
	c.Timeout = 10 * time.Second
	return c
}

// A child that writes far more than the pipe holds to stderr must not block on
// it: the client drains stderr to the end and keeps none of it.
func TestChildThatWritesMegabytesToStderrFinishes(t *testing.T) {
	for name, tc := range map[string]struct {
		n     int
		first bool
	}{
		"1 MiB before the replies": {1 << 20, true},
		"1 MiB after the replies":  {1 << 20, false},
		"8 MiB before the replies": {8 << 20, true},
		"nothing":                  {0, true},
	} {
		t.Run(name, func(t *testing.T) {
			c := floodJarvis(t, tc.n, tc.first)
			start := time.Now()
			err := c.call(context.Background(), "list", nil, nil, "")
			if err != nil {
				t.Fatalf("call = %v after %s", err, time.Since(start))
			}
		})
	}
}
