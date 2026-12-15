package srcutil

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/bharathvbcr/Vani/internal/egress"
)

// NewAttemptTimeoutDoer returns an egress.Doer that bounds each HTTP attempt
// (connection through body read) to timeout without cutting short retry sleeps
// on the parent context. When an attempt times out while the parent context is
// still active, onTimeout (if non-nil) is invoked so the caller can cancel the
// fetch context and prevent srcutil from sleeping to retry a hung host.
//
// If next is nil, NewAttemptTimeoutDoer returns nil. If timeout <= 0, it
// returns next unchanged.
func NewAttemptTimeoutDoer(next egress.Doer, timeout time.Duration, onTimeout context.CancelFunc) egress.Doer {
	if next == nil || timeout <= 0 {
		return next
	}
	return &attemptTimeoutDoer{
		next:      next,
		timeout:   timeout,
		onTimeout: onTimeout,
	}
}

type attemptTimeoutDoer struct {
	next      egress.Doer
	timeout   time.Duration
	onTimeout context.CancelFunc
}

func (a *attemptTimeoutDoer) Do(ctx context.Context, req *http.Request) (*http.Response, error) {
	if a.timeout <= 0 {
		return a.next.Do(ctx, req)
	}
	rctx, cancel := context.WithTimeout(ctx, a.timeout)
	resp, err := a.next.Do(rctx, req.Clone(rctx))
	if err != nil {
		timedOut := ctx.Err() == nil && errors.Is(rctx.Err(), context.DeadlineExceeded)
		cancel()
		if timedOut {
			if a.onTimeout != nil {
				a.onTimeout()
			}
			return nil, fmt.Errorf("timed out after %s: %w", a.timeout, context.DeadlineExceeded)
		}
		return nil, err
	}
	if resp == nil || resp.Body == nil {
		cancel()
		return resp, nil
	}
	resp.Body = &timeoutReadCloser{
		ReadCloser: resp.Body,
		cancel:     cancel,
		parent:     ctx,
		rctx:       rctx,
		timeout:    a.timeout,
		onTimeout:  a.onTimeout,
	}
	return resp, nil
}

type timeoutReadCloser struct {
	io.ReadCloser
	cancel    context.CancelFunc
	parent    context.Context
	rctx      context.Context
	timeout   time.Duration
	onTimeout context.CancelFunc
}

func (t *timeoutReadCloser) Read(p []byte) (int, error) {
	n, err := t.ReadCloser.Read(p)
	if err != nil && !errors.Is(err, io.EOF) && t.parent.Err() == nil && errors.Is(t.rctx.Err(), context.DeadlineExceeded) {
		if t.onTimeout != nil {
			t.onTimeout()
		}
		return n, fmt.Errorf("timed out after %s: %w", t.timeout, context.DeadlineExceeded)
	}
	return n, err
}

func (t *timeoutReadCloser) Close() error {
	err := t.ReadCloser.Close()
	t.cancel()
	return err
}
