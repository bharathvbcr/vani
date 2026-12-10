//go:build darwin || linux || freebsd || netbsd || openbsd

package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"time"
)

// startCDPBrowser launches a headless Chrome process in its own process group
// connected over --remote-debugging-pipe (FD 3 and FD 4) with a private 0700
// profile directory.
func startCDPBrowser(ctx context.Context) (*cdpBrowser, error) {
	bin, err := chromePath()
	if err != nil {
		return nil, err
	}
	prof, err := os.MkdirTemp("", "rkb-chrome-worker-")
	if err != nil {
		return nil, fmt.Errorf("chrome profile dir: %v", err)
	}
	if err := os.Chmod(prof, 0o700); err != nil {
		_ = os.RemoveAll(prof)
		return nil, fmt.Errorf("chmod chrome profile dir: %v", err)
	}

	chromeR, goW, err := os.Pipe()
	if err != nil {
		_ = os.RemoveAll(prof)
		return nil, fmt.Errorf("cdp in pipe: %v", err)
	}
	goR, chromeW, err := os.Pipe()
	if err != nil {
		_ = chromeR.Close()
		_ = goW.Close()
		_ = os.RemoveAll(prof)
		return nil, fmt.Errorf("cdp out pipe: %v", err)
	}

	cmd := exec.CommandContext(rootContext(), bin, cdpChromeArgs(prof)...)
	cmd.ExtraFiles = []*os.File{chromeR, chromeW} // FD 3 = read, FD 4 = write
	ownGroup(cmd)

	if err := cmd.Start(); err != nil {
		_ = chromeR.Close()
		_ = goW.Close()
		_ = goR.Close()
		_ = chromeW.Close()
		_ = os.RemoveAll(prof)
		return nil, fmt.Errorf("start chrome: %v", err)
	}
	// Parent closes Chrome's ends of the pipes so EOF is observed on exit.
	_ = chromeR.Close()
	_ = chromeW.Close()
	trackGroup(cmd)

	b := newCDPBrowser(cmd, prof, goW, goR)

	// Verify CDP handshake before handing out the browser.
	pingCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	var ver struct {
		Product string `json:"product"`
	}
	if err := b.call(pingCtx, "", "Browser.getVersion", nil, &ver); err != nil {
		b.close()
		return nil, fmt.Errorf("chrome cdp handshake: %v", err)
	}
	return b, nil
}
