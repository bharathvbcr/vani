package page

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/sources/srctest"
)

// A robots.txt redirect whose own body is over maxRobotsBytes still reaches
// its destination: the cap is the robots document's, not the hop's.
func TestRobotsRedirectBodyNotChargedToRobotsLimit(t *testing.T) {
	t.Parallel()
	d := srctest.New(map[string]srctest.Reply{
		"https://acme.example/robots.txt": {
			Status: http.StatusFound,
			Header: http.Header{"Location": {"/static/robots.txt"}},
			Body:   []byte(strings.Repeat("#", maxRobotsBytes+1)),
		},
		"https://acme.example/static/robots.txt": {Status: http.StatusOK, Body: []byte("User-agent: *\nDisallow: /x\n")},
	})
	body, found, err := readRobotsUncached(context.Background(), d, "acme.example", time.Second, "unknown")
	if err != nil || !found || !strings.Contains(string(body), "Disallow: /x") {
		t.Fatalf("body=%q found=%v err=%v, want the destination robots.txt", body, found, err)
	}

	// The destination's own cap still holds.
	big := srctest.New(map[string]srctest.Reply{
		"https://acme.example/robots.txt":        {Status: http.StatusFound, Header: http.Header{"Location": {"/static/robots.txt"}}},
		"https://acme.example/static/robots.txt": {Status: http.StatusOK, Body: []byte(strings.Repeat("#", maxRobotsBytes+1))},
	})
	if _, _, err := readRobotsUncached(context.Background(), big, "acme.example", time.Second, "unknown"); err == nil {
		t.Fatal("oversized destination robots.txt accepted")
	}
}
