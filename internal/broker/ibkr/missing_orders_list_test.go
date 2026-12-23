package ibkr

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func TestReplyWithoutOrdersListNeverReleasesALostSubmitForRetry(t *testing.T) {
	for name, reply := range map[string]string{
		"error body":  `{"error":"not authenticated"}`,
		"empty body":  `{}`,
		"null orders": `{"orders":null,"snapshot":true}`,
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				script := &liveOrdersScript{replies: []string{reply}}
				g := newPaperExecutor(t, newScriptedClient(t, map[string]int64{"IBM": 8314}, script.serve))
				if rep, err := g.Dispatch(context.Background(), nil, buyFiveIBM(t, "cid-1")); err == nil || rep.State != execution.StateUnknown {
					t.Fatalf("a lost submit reply must be Unknown, got rep=%+v err=%v", rep, err)
				}
				time.Sleep(31 * time.Second)
				rep, err := g.ResolveUnknown(context.Background(), "cid-1", timeline.Date{}, true)
				if !errors.Is(err, execution.ErrPayloadInvalid) || rep.State != execution.StateUnknown {
					t.Fatalf("expected Unknown with ErrPayloadInvalid, got rep=%+v err=%v", rep, err)
				}
			})
		})
	}
}

func TestEmptyThenMissingOrdersListIsInvalid(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		script := &liveOrdersScript{replies: []string{`{"orders":[],"snapshot":true}`, `{"error":"not authenticated"}`}}
		c := newScriptedClient(t, nil, script.serve)
		if _, err := c.FetchAccountState(context.Background()); !errors.Is(err, execution.ErrPayloadInvalid) {
			t.Fatalf("expected ErrPayloadInvalid, got %v", err)
		}
	})
}
