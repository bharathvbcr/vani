package main

import "syscall"

// maxRSSBytes is ru_maxrss in bytes: Darwin reports bytes.
func maxRSSBytes(ru syscall.Rusage) int64 { return ru.Maxrss }
