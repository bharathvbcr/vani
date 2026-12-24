package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"syscall"
	"time"
)

const (
	controlProtocol = 1
	maxRequestLine  = 64 << 10
	// maxReplyLine bounds a reply. The catalog is the largest and stays well
	// under it; a longer line is a fault, not data to buffer.
	maxReplyLine = 1 << 20
	dialTimeout  = 3 * time.Second
	callTimeout  = 20 * time.Second // for what the app answers from memory; see opTimeout
	stopTimeout  = 90 * time.Second // the recorder finishes and renames its file
)

// errNotRunning is a root with no app listening on its socket.
var errNotRunning = errors.New("the demo app is not running (vani-demo launch)")

// controlError is the app's ok:false.
type controlError struct{ Op, Code, Msg string }

func (e *controlError) Error() string { return fmt.Sprintf("%s: %s (%s)", e.Op, e.Msg, e.Code) }

// controller sends one control request. The player takes it so a test can stand
// in for the app.
type controller interface {
	call(ctx context.Context, op string, args any, timeout time.Duration) (jsontext.Value, error)
}

// client is one connection to the demo app. Requests go one at a time, so a
// reply belongs to the request before it; anything else ends the connection.
type client struct {
	conn net.Conn
	r    *bufio.Reader
	id   int64
	dead error
}

func dial(ctx context.Context, l layout) (*client, error) {
	st, err := os.Lstat(l.socket())
	if errors.Is(err, os.ErrNotExist) {
		return nil, errNotRunning
	}
	if err != nil {
		return nil, err
	}
	if st.Mode()&os.ModeSocket == 0 {
		return nil, fmt.Errorf("%s is not a socket", l.socket())
	}
	if err := checkOwner(l.socket(), st); err != nil {
		return nil, err
	}
	d := net.Dialer{Timeout: dialTimeout}
	conn, err := d.DialContext(ctx, "unix", l.socket())
	if errors.Is(err, syscall.ECONNREFUSED) {
		return nil, errNotRunning // the socket outlived the app that made it
	}
	if err != nil {
		return nil, fmt.Errorf("connect to the demo app: %w", err)
	}
	return &client{conn: conn, r: bufio.NewReaderSize(conn, 64<<10)}, nil
}

func (c *client) Close() { _ = c.conn.Close() }

type controlRequest struct {
	ID   int64  `json:"id"`
	Op   string `json:"op"`
	Args any    `json:"args,omitempty"`
}

type controlReply struct {
	ID     *int64         `json:"id"`
	OK     *bool          `json:"ok"`
	Result jsontext.Value `json:"result"`
	Code   string         `json:"code"`
	Error  string         `json:"error"`
}

// call sends op and waits for its reply. A connection whose reply did not come,
// or came for another request, is not used again: the late reply would be taken
// for the next one's.
func (c *client) call(ctx context.Context, op string, args any, timeout time.Duration) (jsontext.Value, error) {
	if c.dead != nil {
		return nil, fmt.Errorf("%s: the connection already failed: %w", op, c.dead)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	c.id++
	line, err := json.Marshal(controlRequest{ID: c.id, Op: op, Args: args}, json.Deterministic(true))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", op, err)
	}
	if len(line)+1 > maxRequestLine {
		return nil, usagef("%s: the request is %d bytes, the app takes %d", op, len(line)+1, maxRequestLine)
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	// A cancelled context unblocks the read by moving the deadline to the past.
	stop := context.AfterFunc(ctx, func() { _ = c.conn.SetDeadline(time.Unix(1, 0)) })
	defer stop()
	fail := func(err error) (jsontext.Value, error) {
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		c.dead = err
		c.Close()
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, fmt.Errorf("%s: no reply within %v: %w", op, timeout, err)
		}
		return nil, fmt.Errorf("%s: %w", op, err)
	}
	if _, err := c.conn.Write(append(line, '\n')); err != nil {
		return fail(goneErr(err))
	}
	raw, err := readLine(c.r, maxReplyLine)
	if err != nil {
		return fail(goneErr(err))
	}
	var rep controlReply
	if err := json.Unmarshal(raw, &rep); err != nil {
		return fail(fmt.Errorf("the app's reply is not a control reply: %w", err))
	}
	if rep.ID == nil || *rep.ID != c.id || rep.OK == nil {
		return fail(fmt.Errorf("the app's reply does not answer request %d", c.id))
	}
	if !*rep.OK {
		if rep.Code == "" {
			rep.Code = "internal"
		}
		if rep.Error == "" {
			rep.Error = "the app gave no reason"
		}
		return nil, &controlError{Op: op, Code: rep.Code, Msg: rep.Error}
	}
	return rep.Result, nil
}

// goneErr words a connection the app closed.
func goneErr(err error) error {
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, syscall.EPIPE) || errors.Is(err, syscall.ECONNRESET) {
		return fmt.Errorf("the demo app closed the connection: %w", err)
	}
	return err
}

func readLine(r *bufio.Reader, limit int) ([]byte, error) {
	var buf bytes.Buffer
	for {
		part, err := r.ReadSlice('\n')
		if buf.Len()+len(part) > limit {
			return nil, fmt.Errorf("reply longer than %d bytes", limit)
		}
		buf.Write(part)
		switch {
		case err == nil:
			return buf.Bytes(), nil
		case errors.Is(err, bufio.ErrBufferFull):
		case errors.Is(err, io.EOF) && buf.Len() > 0:
			return nil, io.ErrUnexpectedEOF
		default:
			return nil, err
		}
	}
}

type helloReply struct {
	Protocol   int    `json:"protocol"`
	AppVersion string `json:"app_version"`
	PID        int    `json:"pid"`
	Root       string `json:"root"`
	Recorder   struct {
		Backend string `json:"backend"`
	} `json:"recorder"`
}

// connect dials the root's app and checks it is one this tool can drive: the
// protocol it speaks, and that it runs on this root and not another.
func connect(ctx context.Context, l layout) (*client, helloReply, error) {
	c, err := dial(ctx, l)
	if err != nil {
		return nil, helloReply{}, err
	}
	h, err := c.hello(ctx, l)
	if err != nil {
		c.Close()
		return nil, h, err
	}
	return c, h, nil
}

func (c *client) hello(ctx context.Context, l layout) (helloReply, error) {
	var h helloReply
	raw, err := c.call(ctx, "hello", nil, dialTimeout+2*time.Second)
	if err != nil {
		return h, err
	}
	if err := json.Unmarshal(raw, &h); err != nil {
		return h, fmt.Errorf("hello: %w", err)
	}
	if h.Protocol != controlProtocol {
		return h, fmt.Errorf("the app speaks control protocol %d, this vani-demo %d; rebuild both from one checkout", h.Protocol, controlProtocol)
	}
	if !samePath(h.Root, l.root) {
		return h, fmt.Errorf("the app listening there runs on root %q, not %q", h.Root, l.root)
	}
	return h, nil
}

func samePath(a, b string) bool {
	if a == b {
		return true
	}
	x, errX := os.Stat(a)
	y, errY := os.Stat(b)
	return errX == nil && errY == nil && os.SameFile(x, y)
}
