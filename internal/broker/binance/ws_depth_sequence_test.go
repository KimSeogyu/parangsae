package binance

import (
	"net/http"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/pit"
)

func TestPerpDepthSkipsDeltaAlreadyInSnapshot(t *testing.T) {
	v := &feedVenue{
		frames: []string{
			`{"e":"depthUpdate","E":1700000000160,"s":"BTCUSDT","U":98,"u":100,"pu":97,"b":[["65000","2"]],"a":[]}`,
			`{"e":"depthUpdate","E":1700000000170,"s":"BTCUSDT","U":105,"u":110,"pu":100,"b":[["65000","3"]],"a":[]}`,
		},
		depth: func(w http.ResponseWriter, _ int64) { serveDepthSnapshot(w, "100") },
	}
	feed, out := startFeed(t, v, FeedConfig{Venue: VenuePerp, SubscribeDepth: true, InitialBackoff: 5 * time.Millisecond})
	var got []pit.OrderBookL2
	for len(got) < 2 {
		select {
		case f := <-out:
			got = append(got, f.Payload.(pit.OrderBookL2))
		case <-time.After(5 * time.Second):
			t.Fatalf("timed out with %d book facts, last error %v", len(got), feed.LastError())
		}
	}
	if !got[0].IsSnapshot || got[0].Sequence != 100 || got[1].IsSnapshot || got[1].Sequence != 110 {
		t.Fatalf("want snapshot 100 then delta 110, got %+v", got)
	}
	if feed.ResyncCount() != 0 || v.snapshots.Load() != 1 {
		t.Fatalf("linked deltas must not resync: resyncs=%d snapshots=%d", feed.ResyncCount(), v.snapshots.Load())
	}
}
