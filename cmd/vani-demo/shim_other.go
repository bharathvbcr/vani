//go:build !darwin

package main

import "errors"

const canSandbox = false

var errNoSandbox = errors.New("the demo runs vani in a macOS sandbox, which this system does not have")

func sandboxed(layout, []string) ([]string, error) { return nil, errNoSandbox }
