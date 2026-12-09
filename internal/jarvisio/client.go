// Package jarvisio talks to `jarvis serve` on stdin and stdout. There is no
// network listener. Contact values travel only on that pipe, in the get
// result, and never into a log line this package writes.
package jarvisio

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

const (
	// Application is Vani's inputs profile.
	Application = "vani"

	opPut  = "jarvis.inputs.put"
	opList = "jarvis.inputs.list-keys"
	opGet  = "jarvis.inputs.get"

	// CodeJarvis is a refused input. CodeBadRequest is a request jarvis could
	// not decode. CodeUnavailable means serve was not asked or did not answer.
	CodeJarvis      = "E_JARVIS"
	CodeBadRequest  = "E_BAD_REQUEST"
	CodeUnavailable = "unavailable"

	bankMissing = "bank executable is missing"

	defaultTimeout = 8 * time.Second
	maxTimeout     = 20 * time.Second
	maxReplyBytes  = 1 << 20
)

// Error is a failed jarvis call. Message never includes a contact value this
// client sent or received.
type Error struct {
	Code    string
	Message string
}

func (e *Error) Error() string {
	if e == nil {
		return ""
	}
	return e.Code + ": " + e.Message
}

// BankMissing reports that a read failed because the configured bank path is
// not a regular file. That is not an empty catalog.
func BankMissing(err error) bool {
	var e *Error
	return errors.As(err, &e) && strings.Contains(e.Message, bankMissing)
}

// Unavailable reports that jarvis serve was not asked or did not answer.
func Unavailable(err error) bool {
	var e *Error
	return errors.As(err, &e) && e.Code == CodeUnavailable
}

// Client runs one `jarvis serve` process per call.
type Client struct {
	// Binary is the jarvis executable. Root is the product root that holds
	// profiles/vani.json. Bank defaults to <Root>/build/jarvis-bank.
	Binary  string
	Root    string
	Bank    string
	Timeout time.Duration
}

// BankPath is the bank executable jarvis is pointed at.
func (c Client) BankPath() string {
	if c.Bank != "" {
		return c.Bank
	}
	return filepath.Join(c.Root, "build", "jarvis-bank")
}

func (c Client) timeout() time.Duration {
	if c.Timeout <= 0 {
		return defaultTimeout
	}
	if c.Timeout > maxTimeout {
		return maxTimeout
	}
	return c.Timeout
}

type stringValue struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// PutItem is one key/value pair for PutMany.
type PutItem struct {
	Key  string
	Text string
}

// PutFailure is one item that PutMany could not store.
type PutFailure struct {
	Key string
	Err error
}

// Put stores one sensitive string. A later list or get can still fail when
// the bank executable is missing; that does not undo the store.
func (c Client) Put(ctx context.Context, key, text string) error {
	var out struct {
		Stored bool `json:"stored"`
	}
	err := c.call(ctx, opPut, map[string]any{
		"application": Application,
		"key":         key,
		"value":       stringValue{Type: "string", Text: text},
	}, &out, text)
	if err != nil {
		return err
	}
	if !out.Stored {
		return &Error{Code: CodeJarvis, Message: "jarvis did not store the input"}
	}
	return nil
}

// List returns the stored keys. A bank-missing failure is an error, never an
// empty slice.
func (c Client) List(ctx context.Context) ([]string, error) {
	var out struct {
		Keys []string `json:"keys"`
	}
	if err := c.call(ctx, opList, map[string]string{"application": Application}, &out, ""); err != nil {
		return nil, err
	}
	if out.Keys == nil {
		out.Keys = []string{}
	}
	return out.Keys, nil
}

// Get returns the stored text for key.
func (c Client) Get(ctx context.Context, key string) (string, error) {
	var out struct {
		Key   string      `json:"key"`
		Value stringValue `json:"value"`
	}
	if err := c.call(ctx, opGet, map[string]string{"application": Application, "key": key}, &out, ""); err != nil {
		return "", err
	}
	if out.Value.Type != "string" || out.Value.Text == "" {
		return "", &Error{Code: CodeJarvis, Message: "jarvis returned no string value"}
	}
	return out.Value.Text, nil
}

// GetAll lists all stored keys and reads every key's value over a single
// `jarvis serve` process. A bank-missing failure is an error, never an empty
// catalog.
func (c Client) GetAll(ctx context.Context) ([]string, map[string]string, error) {
	s, err := c.startSession(ctx)
	if err != nil {
		return nil, nil, err
	}
	defer s.close()

	helloParams, _ := json.Marshal(map[string]any{"protocol": 1, "host": "vani"})
	listParams, _ := json.Marshal(map[string]string{"application": Application})
	writeErr := s.enc.Encode(request{ID: "h", Op: "hello", Params: helloParams})
	if writeErr == nil {
		writeErr = s.enc.Encode(request{ID: "l", Op: opList, Params: listParams})
	}
	var hello, listResp response
	if err := s.dec.Decode(&hello); err != nil || hello.ID != "h" {
		return nil, nil, s.noReply(writeErr)
	}
	if !hello.OK {
		return nil, nil, jarvisError(hello)
	}
	if err := s.dec.Decode(&listResp); err != nil || listResp.ID != "l" {
		return nil, nil, s.noReply(writeErr)
	}
	if !listResp.OK {
		return nil, nil, jarvisError(listResp)
	}
	var listOut struct {
		Keys []string `json:"keys"`
	}
	if err := json.Unmarshal(listResp.Result, &listOut); err != nil {
		return nil, nil, &Error{Code: CodeBadRequest, Message: "jarvis reply could not be decoded"}
	}
	if listOut.Keys == nil {
		listOut.Keys = []string{}
	}
	if len(listOut.Keys) > 64 {
		return nil, nil, &Error{Code: CodeBadRequest, Message: "jarvis returned too many keys"}
	}
	values := make(map[string]string, len(listOut.Keys))
	if len(listOut.Keys) == 0 {
		_ = s.stdin.Close()
		return listOut.Keys, values, nil
	}
	for i, key := range listOut.Keys {
		if writeErr != nil {
			break
		}
		getParams, err := json.Marshal(map[string]string{"application": Application, "key": key})
		if err != nil {
			return nil, nil, &Error{Code: CodeBadRequest, Message: "could not encode the request"}
		}
		writeErr = s.enc.Encode(request{ID: batchID("g", i), Op: opGet, Params: getParams})
	}
	_ = s.stdin.Close()

	for i, key := range listOut.Keys {
		var resp response
		if err := s.dec.Decode(&resp); err != nil || resp.ID != batchID("g", i) {
			return nil, nil, s.noReply(writeErr)
		}
		if !resp.OK {
			return nil, nil, jarvisError(resp)
		}
		var out struct {
			Key   string      `json:"key"`
			Value stringValue `json:"value"`
		}
		if err := json.Unmarshal(resp.Result, &out); err != nil {
			return nil, nil, &Error{Code: CodeBadRequest, Message: "jarvis reply could not be decoded"}
		}
		if out.Value.Type != "string" || out.Value.Text == "" {
			return nil, nil, &Error{Code: CodeJarvis, Message: "jarvis returned no string value"}
		}
		values[key] = out.Value.Text
	}
	return listOut.Keys, values, nil
}

// PutMany stores multiple sensitive strings over a single `jarvis serve`
// process. Every item's text is redacted from any error message Jarvis returns.
func (c Client) PutMany(ctx context.Context, items []PutItem) ([]string, []PutFailure) {
	stored := []string{}
	if len(items) == 0 {
		return stored, nil
	}
	secrets := make([]string, 0, len(items))
	for _, it := range items {
		if it.Text != "" {
			secrets = append(secrets, it.Text)
		}
	}
	failAll := func(from int, err error, failed []PutFailure) ([]string, []PutFailure) {
		for i := from; i < len(items); i++ {
			failed = append(failed, PutFailure{Key: items[i].Key, Err: err})
		}
		return stored, failed
	}
	s, err := c.startSession(ctx)
	if err != nil {
		return failAll(0, err, nil)
	}
	defer s.close()

	helloParams, _ := json.Marshal(map[string]any{"protocol": 1, "host": "vani"})
	writeErr := s.enc.Encode(request{ID: "h", Op: "hello", Params: helloParams})
	for i, it := range items {
		if writeErr != nil {
			break
		}
		rawParams, err := json.Marshal(map[string]any{
			"application": Application,
			"key":         it.Key,
			"value":       stringValue{Type: "string", Text: it.Text},
		})
		if err != nil {
			return failAll(0, &Error{Code: CodeBadRequest, Message: "could not encode the request"}, nil)
		}
		writeErr = s.enc.Encode(request{ID: batchID("p", i), Op: opPut, Params: rawParams})
	}
	_ = s.stdin.Close()

	var hello response
	if err := s.dec.Decode(&hello); err != nil || hello.ID != "h" {
		return failAll(0, s.noReply(writeErr), nil)
	}
	if !hello.OK {
		return failAll(0, jarvisError(hello, secrets...), nil)
	}

	var failed []PutFailure
	for i, it := range items {
		var resp response
		if err := s.dec.Decode(&resp); err != nil || resp.ID != batchID("p", i) {
			return failAll(i, s.noReply(writeErr), failed)
		}
		if !resp.OK {
			failed = append(failed, PutFailure{Key: it.Key, Err: jarvisError(resp, secrets...)})
			continue
		}
		var out struct {
			Stored bool `json:"stored"`
		}
		if err := json.Unmarshal(resp.Result, &out); err != nil {
			failed = append(failed, PutFailure{Key: it.Key, Err: &Error{Code: CodeBadRequest, Message: "jarvis reply could not be decoded"}})
			continue
		}
		if !out.Stored {
			failed = append(failed, PutFailure{Key: it.Key, Err: &Error{Code: CodeJarvis, Message: "jarvis did not store the input"}})
			continue
		}
		stored = append(stored, it.Key)
	}
	return stored, failed
}

func batchID(prefix string, i int) string {
	// Small integer IDs ("g0", "p0", ...) without importing strconv.
	const digits = "0123456789"
	if i < 10 {
		return prefix + digits[i:i+1]
	}
	var buf [24]byte
	pos := len(buf)
	for n := i; n > 0; n /= 10 {
		pos--
		buf[pos] = digits[n%10]
	}
	return prefix + string(buf[pos:])
}

type request struct {
	ID     string          `json:"id"`
	Op     string          `json:"op"`
	Params json.RawMessage `json:"params,omitempty"`
}

type response struct {
	ID     string          `json:"id"`
	OK     bool            `json:"ok"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error,omitempty"`
}

type session struct {
	cancel context.CancelFunc
	stdin  io.WriteCloser
	enc    *json.Encoder
	dec    *json.Decoder
	errCh  chan error
	closed bool
}

func (s *session) close() {
	if s.closed {
		return
	}
	s.closed = true
	_ = s.stdin.Close()
	s.cancel()
	<-s.errCh
}

func (s *session) noReply(writeErr error) error {
	s.close()
	if writeErr != nil {
		return &Error{Code: CodeUnavailable, Message: "jarvis serve did not start"}
	}
	return &Error{Code: CodeUnavailable, Message: "jarvis serve did not answer"}
}

func (c Client) startSession(ctx context.Context) (*session, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if c.Binary == "" || c.Root == "" {
		return nil, &Error{Code: CodeUnavailable, Message: "jarvis serve is not configured"}
	}
	if !filepath.IsAbs(c.Binary) || !filepath.IsAbs(c.Root) {
		return nil, &Error{Code: CodeUnavailable, Message: "jarvis binary and root must be absolute paths"}
	}
	info, err := os.Lstat(c.Binary)
	if err != nil || !info.Mode().IsRegular() {
		return nil, &Error{Code: CodeUnavailable, Message: "jarvis executable is missing"}
	}
	ctx, cancel := context.WithTimeout(ctx, c.timeout())

	cmd := exec.CommandContext(ctx, c.Binary, "serve", "--root", c.Root, "--bank", c.BankPath())
	// Wait must never depend on a descendant: it closes the pipes once the
	// child has exited, and WaitDelay bounds anything it would still wait on to
	// one second after the call's own deadline. The client starts the child in
	// the caller's process group and does not signal descendants: one that
	// outlives the child is left running, but its writes to the closed stderr
	// pipe fail, so a stderr-only flood ends with the call.
	cmd.WaitDelay = time.Second
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "TMPDIR=" + os.TempDir()}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		cancel()
		return nil, &Error{Code: CodeUnavailable, Message: "jarvis serve did not start"}
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		cancel()
		return nil, &Error{Code: CodeUnavailable, Message: "jarvis serve did not start"}
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		cancel()
		return nil, &Error{Code: CodeUnavailable, Message: "jarvis serve did not start"}
	}
	if err := cmd.Start(); err != nil {
		cancel()
		return nil, &Error{Code: CodeUnavailable, Message: "jarvis serve did not start"}
	}
	// Drain stderr, keeping none of it: a child that writes more than the pipe
	// holds would otherwise block on it and never reply. This ends when the
	// pipe does, which is when Wait closes it (below), not when every holder of
	// the write end has gone: a descendant that inherited stderr cannot hold the
	// call.
	go func() { _, _ = io.Copy(io.Discard, stderr) }()
	errCh := make(chan error, 1)
	go func() {
		// Wait closes the stdout pipe when the process has exited, and replies
		// the process wrote just before exiting (it exits on stdin EOF) are
		// still in that pipe: closing it under the reader below loses them, and
		// the call reads as "did not answer". So Wait runs only once the
		// replies are read (every path below calls cancel first) or the
		// deadline killed the process, whose pipe then holds nothing to lose.
		<-ctx.Done()
		errCh <- cmd.Wait()
	}()
	return &session{
		cancel: cancel,
		stdin:  stdin,
		enc:    json.NewEncoder(stdin),
		dec:    json.NewDecoder(io.LimitReader(stdout, maxReplyBytes)),
		errCh:  errCh,
	}, nil
}

func (c Client) call(ctx context.Context, op string, params any, dest any, secret string) error {
	rawParams, err := json.Marshal(params)
	if err != nil {
		return &Error{Code: CodeBadRequest, Message: "could not encode the request"}
	}
	s, err := c.startSession(ctx)
	if err != nil {
		return err
	}
	defer s.close()

	helloParams, _ := json.Marshal(map[string]any{"protocol": 1, "host": "vani"})
	writeErr := s.enc.Encode(request{ID: "h", Op: "hello", Params: helloParams})
	if writeErr == nil {
		writeErr = s.enc.Encode(request{ID: "c", Op: op, Params: rawParams})
	}
	_ = s.stdin.Close()
	// A failed write (EPIPE: the child exited without reading stdin) does not
	// discard replies the child already wrote: they are read below, bounded by
	// maxReplyBytes and the call's deadline like any other, and used when both
	// are complete and valid. Only when they are not does the write error name
	// the failure: serve did not start.
	var hello, call response
	if err := s.dec.Decode(&hello); err != nil || hello.ID != "h" {
		return s.noReply(writeErr)
	}
	if !hello.OK {
		return jarvisError(hello, secret)
	}
	if err := s.dec.Decode(&call); err != nil || call.ID != "c" {
		return s.noReply(writeErr)
	}
	// The reply is in hand. Stop the process rather than waiting out its shutdown.
	s.close()
	if !call.OK {
		return jarvisError(call, secret)
	}
	if dest == nil {
		return nil
	}
	if err := json.Unmarshal(call.Result, dest); err != nil {
		return &Error{Code: CodeBadRequest, Message: "jarvis reply could not be decoded"}
	}
	return nil
}

func jarvisError(r response, secrets ...string) error {
	code, msg := CodeJarvis, "jarvis refused the input"
	if r.Error != nil {
		if r.Error.Code != "" {
			code = r.Error.Code
		}
		if r.Error.Message != "" {
			msg = r.Error.Message
		}
	}
	for _, secret := range secrets {
		if secret != "" {
			msg = strings.ReplaceAll(msg, secret, "[redacted]")
		}
	}
	if code != CodeJarvis && code != CodeBadRequest {
		code = CodeJarvis
	}
	return &Error{Code: code, Message: msg}
}

// NotStored reports a key with no value, so callers can tell it from a read
// that did not run.
func NotStored(err error) bool {
	var e *Error
	return errors.As(err, &e) && e.Code == CodeJarvis && strings.Contains(e.Message, "not stored")
}
