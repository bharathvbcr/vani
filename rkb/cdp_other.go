//go:build !(darwin || linux || freebsd || netbsd || openbsd)

package main

import "context"

func startCDPBrowser(ctx context.Context) (*cdpBrowser, error) {
	return nil, errCDPUnsupported
}
