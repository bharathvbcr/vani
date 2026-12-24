package main

import (
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// TestSandbox shows the profile closes the network, the owner's files and
// everything outside the root, each beside the same call without it.
func TestSandbox(t *testing.T) {
	l := newRoot(t)
	owner := shortDir(t)
	secret := filepath.Join(owner, "Library", "Application Support", "Vani", "config.json")
	if err := os.MkdirAll(filepath.Dir(secret), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(secret, []byte("owner"), 0o600); err != nil {
		t.Fatal(err)
	}
	profile, err := sandboxProfile(l, owner)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	_, port, err := net.SplitHostPort(ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	for name, argv := range map[string][]string{
		"network":       {"/usr/bin/nc", "-z", "-w", "2", "127.0.0.1", port},
		"owner's files": {"/bin/cat", secret},
		"outside write": {"/usr/bin/touch", filepath.Join(owner, "x")},
	} {
		if out, err := exec.Command(argv[0], argv[1:]...).CombinedOutput(); err != nil {
			t.Fatalf("%s: the call fails without the sandbox too, so it shows nothing: %v %s", name, err, out)
		}
		if err := exec.Command("/usr/bin/sandbox-exec", append([]string{"-p", profile}, argv...)...).Run(); err == nil {
			t.Errorf("%s: allowed in the sandbox", name)
		}
	}
	if out, err := exec.Command("/usr/bin/sandbox-exec", "-p", profile, "/usr/bin/touch", filepath.Join(l.state(), "x")).CombinedOutput(); err != nil {
		t.Errorf("the root is closed too: %v %s", err, out)
	}
}
