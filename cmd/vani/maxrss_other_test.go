//go:build !darwin && !windows

package main

import "syscall"

// maxRSSBytes is ru_maxrss in bytes: Linux and the BSDs report KiB.
func maxRSSBytes(ru syscall.Rusage) int64 { return ru.Maxrss << 10 }
