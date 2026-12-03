package ledger

import "github.com/bharathvbcr/Vani/internal/fileid"

// FileID identifies the events file a fold and a checkpoint were taken of, so
// a reader can tell it from one renamed over it.
type FileID = fileid.ID
