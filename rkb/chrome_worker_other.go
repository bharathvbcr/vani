//go:build !(darwin || linux || freebsd || netbsd || openbsd)

package main

import (
	"context"
	"errors"
)

func cmdChromeWorker(a *args) {
	die("chrome-worker is not supported on this platform")
}

func fitViaWorker(ctx context.Context, baseDir string, spec fitSpec) (cdpFitResult, error) {
	return cdpFitResult{}, errors.New("chrome-worker is not supported on this platform")
}
