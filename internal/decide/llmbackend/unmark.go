package llmbackend

import "github.com/bharathvbcr/Vani/internal/promptframe"

// MarkerRemoved replaces anything Unmark takes for a frame marker.
const MarkerRemoved = promptframe.MarkerRemoved

// Unmark neutralises anything in s that could pass for a frame marker
// (BeginMarker or EndMarker). Owned by internal/promptframe.
func Unmark(s string) string { return promptframe.Unmark(s) }
