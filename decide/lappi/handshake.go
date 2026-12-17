package lappi

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"time"

	"github.com/bharathvbcr/decide/internal/jsonwire"
)

// HandshakeRequest asks a Lappi daemon for its active checkpoint version.
type HandshakeRequest struct {
	SchemaVersion int    `json:"schema_version"`
	Op            string `json:"op"`
}

// Handshake queries the Lappi daemon for its active checkpoint version string.
// Older daemons that do not implement the handshake op, return an empty
// version, or are unreachable return ("", false) so callers fall back
// gracefully without failing startup.
func (c *Client) Handshake(ctx context.Context) (string, bool) {
	if ctx.Err() != nil {
		return "", false
	}
	line, err := json.Marshal(HandshakeRequest{
		SchemaVersion: 1,
		Op:            "handshake",
	}, jsonwire.V1Bytes)
	if err != nil || len(line) > MaxPayloadBytes {
		return "", false
	}
	start := time.Now()
	deadline := start.Add(c.timeout)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	raw, kind := c.exchange(ctx, deadline, line)
	if kind != "" {
		return "", false
	}
	return parseHandshakeReply(raw)
}

// parseHandshakeReply strictly validates a handshake reply line:
// status == "ok", schema_version == 1, and a non-empty checkpoint_version
// matching backendPattern (printable ASCII without whitespace, <= 256 bytes).
// An empty checkpoint_version or a refused/error status from an older daemon
// returns ("", false).
func parseHandshakeReply(line []byte) (string, bool) {
	top, err := exactObject(line)
	if err != nil {
		return "", false
	}
	var status string
	if err := strictDecode(top["status"], &status); err != nil || status != "ok" {
		return "", false
	}
	if checkSchemaVersion(top["schema_version"]) != nil {
		return "", false
	}
	rawVer, ok := top["checkpoint_version"]
	if !ok {
		return "", false
	}
	var ver string
	if err := strictDecode(rawVer, &ver); err != nil || ver == "" || !backendPattern.MatchString(ver) {
		return "", false
	}
	for k := range top {
		switch k {
		case "status", "schema_version", "checkpoint_version", "backend":
		default:
			return "", false
		}
	}
	if rawBackend, hasBackend := top["backend"]; hasBackend {
		var backend string
		if err := strictDecode(rawBackend, &backend); err != nil || !backendPattern.MatchString(backend) {
			return "", false
		}
	}
	return ver, true
}

// CheckpointVersion queries the Lappi daemon handshake for its active
// checkpoint version, caching a non-empty version for the life of the Backend.
// If the daemon is unreachable or an older daemon reports no version, it
// returns "".
func (b *Backend) CheckpointVersion(ctx context.Context) string {
	b.mu.Lock()
	if b.checkpointVersion != "" {
		v := b.checkpointVersion
		b.mu.Unlock()
		return v
	}
	b.mu.Unlock()

	if ver, ok := b.client.Handshake(ctx); ok && ver != "" {
		b.mu.Lock()
		b.checkpointVersion = ver
		b.mu.Unlock()
		return ver
	}
	return ""
}

// ReportedVersion returns the last known non-empty checkpoint version observed
// from a handshake or Lappi answer, or "" if none has been observed yet.
func (b *Backend) ReportedVersion() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.checkpointVersion
}

// ensure jsontext import is used cleanly via exactObject return type.
var _ jsontext.Value
