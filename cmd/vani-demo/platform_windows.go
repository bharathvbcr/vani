package main

import (
	"io/fs"
	"os"
	"syscall"
)

// The demo app is a Mac app. This tool only has to build and test elsewhere, so
// the owner and mode checks have nothing to stand on here.
const privateModes = false

func checkOwner(string, fs.FileInfo) error { return nil }

// tryLock has nothing to guard: without the sandbox no vani runs in a root here.
func tryLock(*os.File, bool) (bool, error) { return true, nil }

func ownSession() *syscall.SysProcAttr { return nil }
