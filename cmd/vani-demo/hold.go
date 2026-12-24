package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

// A run the demo starts outlives the command, and the app, that started it, and it
// writes into the root for as long as it goes. A reset under it would have it make
// state/ again in a root whose marker is gone, which nothing would touch again. So
// every vani in the root holds its marker, and a reset asks them to stop and takes
// the marker for itself before it deletes anything.

const (
	stopName  = ".vani-demo-stop"
	stopPoll  = 200 * time.Millisecond
	resetWait = 20 * time.Second // over localGrace, so a vani that must be killed is waited for
)

func (l layout) stopFile() string { return filepath.Join(l.root, stopName) }

var errResetting = refusal{"the demo root is being reset"}

// holdRoot holds the root until the returned file is closed in every process that
// has it. The context ends when a reset asks for the root.
func holdRoot(ctx context.Context, l layout) (context.Context, *os.File, error) {
	f, err := os.Open(l.marker())
	if err != nil {
		return ctx, nil, err
	}
	ok, err := tryLock(f, false)
	if err == nil && (!ok || !sameMarker(f, l) || wantsReset(l)) {
		err = errResetting
	}
	if err != nil {
		return ctx, nil, errors.Join(err, f.Close())
	}
	ctx, cancel := context.WithCancel(ctx)
	go func() {
		defer cancel()
		for pause(ctx, stopPoll) == nil && !wantsReset(l) {
		}
	}()
	return ctx, f, nil
}

func wantsReset(l layout) bool {
	_, err := os.Lstat(l.stopFile())
	return err == nil
}

// sameMarker is false for a marker that was deleted, or made again, since f was
// opened: a lock on it would hold nothing.
func sameMarker(f *os.File, l layout) bool {
	got, err := f.Stat()
	if err != nil {
		return false
	}
	now, err := os.Lstat(l.marker())
	return err == nil && os.SameFile(got, now)
}

// takeRoot stops what still runs in a checked root and keeps anything from
// starting there until release is called.
func takeRoot(ctx context.Context, l layout) (release func(), err error) {
	f, err := os.Open(l.marker())
	if err != nil {
		return nil, err
	}
	release = func() {
		_ = os.Remove(l.stopFile())
		_ = f.Close()
	}
	stop, err := os.OpenFile(l.stopFile(), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err == nil {
		err = stop.Close()
	}
	// One left by a reset that died asks for the same thing.
	if err != nil && !errors.Is(err, fs.ErrExist) {
		_ = f.Close()
		return nil, err
	}
	deadline := time.Now().Add(resetWait)
	for {
		ok, err := tryLock(f, true)
		switch {
		case err != nil:
		case ok && !sameMarker(f, l):
			err = fmt.Errorf("%s was reset by another vani-demo", l.root)
		case ok:
			return release, nil
		case time.Now().After(deadline):
			err = fmt.Errorf("a vani still runs in %s %v after it was asked to stop; nothing was deleted", l.root, resetWait)
		default:
			err = pause(ctx, stopPoll/2)
		}
		if err != nil {
			release()
			return nil, err
		}
	}
}
