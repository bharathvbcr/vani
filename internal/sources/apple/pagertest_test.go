package apple

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources/pagertest"
	"github.com/bharathvbcr/Vani/internal/sources/srctest"
)

func TestFirstPageTotal(t *testing.T) {
	jd := fixture(t)
	u1 := pageURL("x", nil, 1)
	pagertest.Check(t, pagertest.Case{
		List: func(ctx context.Context, payload string) ([]posting.Posting, error) {
			d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
				if r.URL == u1 {
					return srctest.Reply{Status: 200, Body: []byte(payload)}, true
				}
				if rest, ok := strings.CutPrefix(r.URL, "https://jobs.apple.com/en-us/details/"); ok {
					id, _, _ := strings.Cut(rest, "-")
					body := detailsPage(t, with(jd, "positionId", id, "jobNumber", id+"-0001", "postingTitle", "Role "+id))
					return srctest.Reply{Status: 200, Body: []byte(body)}, true
				}
				return srctest.Reply{}, false
			})
			s := &source{d: d, now: func() time.Time { return fixedNow }}
			return s.List(ctx, board("x"))
		},
		Payload: func(total int, ids []int) string {
			rows := make([][3]string, len(ids))
			for i, id := range ids {
				pos := fmt.Sprint(300000000 + id)
				rows[i] = [3]string{pos, "0001", "role-" + pos}
			}
			return searchPage(strconv.Itoa(total), rows...)
		},
		ErrShape: ErrShape,
	})
}
