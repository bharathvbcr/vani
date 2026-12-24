package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const (
	canSandbox  = true
	sandboxExec = "/usr/bin/sandbox-exec"
)

// sandboxProfile is what the real vani may do in a demo. The passthrough table
// already keeps the network commands out; this makes a mistake in it harmless.
// The later rule wins in this language, so each allow follows its deny. The
// loopback is closed too: the owner's own services listen there.
func sandboxProfile(l layout, ownerHome string) (string, error) {
	root, err := filepath.EvalSymlinks(l.root)
	if err != nil {
		return "", err
	}
	if ownerHome, err = filepath.EvalSymlinks(ownerHome); err != nil {
		return "", err
	}
	q := func(path string) string {
		return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(path) + `"`
	}
	return fmt.Sprintf(`(version 1)
(allow default)
(deny network*)
(deny file-write*)
(allow file-write* (subpath %[1]s) (literal "/dev/null") (literal "/dev/zero") (literal "/dev/dtracehelper") (literal "/dev/tty"))
(deny file-read* (subpath %[2]s) (subpath %[3]s) (subpath %[4]s))
(allow file-read* (subpath %[1]s))
(deny mach-lookup (global-name "com.apple.SecurityServer") (global-name "com.apple.securityd.xpc"))
`, q(root), q(filepath.Join(ownerHome, "Library", "Application Support", "Vani")),
		q(filepath.Join(ownerHome, "Library", "Group Containers")), q(filepath.Join(ownerHome, "Library", "Keychains"))), nil
}

// sandboxed is the argument list that runs the real vani in the sandbox.
func sandboxed(l layout, args []string) ([]string, error) {
	home, err := accountHome()
	if err != nil {
		return nil, err
	}
	profile, err := sandboxProfile(l, home)
	if err != nil {
		return nil, err
	}
	if _, err := os.Stat(sandboxExec); err != nil {
		return nil, err
	}
	return append([]string{sandboxExec, "-p", profile, l.realVani()}, args...), nil
}
