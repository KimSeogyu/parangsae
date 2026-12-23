package binance

import (
	"net/http"
	"testing"
	"time"
)

func failEverySecondSnapshot(status int) func(http.ResponseWriter, int64) {
	return func(w http.ResponseWriter, call int64) {
		if call%2 == 0 {
			w.WriteHeader(status)
			return
		}
		serveDepthSnapshot(w, "100")
	}
}

func TestFeedReconnectsQuicklyWhenSyncedSymbolFailsToResync(t *testing.T) {
	v := &feedVenue{
		frames: []string{spotDepthFrame, spotDepthGapFrame},
		depth:  failEverySecondSnapshot(http.StatusInternalServerError),
	}
	startFeed(t, v, FeedConfig{Venue: VenueSpot, SubscribeDepth: true, InitialBackoff: 10 * time.Millisecond})
	waitUntil(t, "12 connections without a growing delay", func() bool { return v.conns.Load() >= 12 })
}

func TestFeedBacksOffWhileOneSymbolNeverSyncs(t *testing.T) {
	v := &feedVenue{
		frames:       []string{spotDepthFrame, ethDepthFrame},
		brokenSymbol: "ETHUSDT",
		depth:        func(w http.ResponseWriter, _ int64) { serveDepthSnapshot(w, "100") },
	}
	_, out := startFeed(t, v, FeedConfig{Venue: VenueSpot, Symbols: []string{"BTCUSDT", "ETHUSDT"}, SubscribeDepth: true, InitialBackoff: 20 * time.Millisecond})
	waitUntil(t, "a retry after BTCUSDT synced", func() bool { return v.conns.Load() >= 3 && len(out) >= 2 })
	time.Sleep(600 * time.Millisecond)
	if n := v.conns.Load(); n > 8 {
		t.Fatalf("one synced symbol must not hide a failing one: got %d connections", n)
	}
}

func TestFeedWaitsMaxBackoffWhenRateLimitNamesNoRetryAfter(t *testing.T) {
	v := &feedVenue{
		frames: []string{spotDepthFrame, spotDepthGapFrame},
		depth:  failEverySecondSnapshot(http.StatusTooManyRequests),
	}
	feed, _ := startFeed(t, v, FeedConfig{Venue: VenueSpot, SubscribeDepth: true, InitialBackoff: 5 * time.Millisecond, MaxBackoff: time.Minute})
	waitUntil(t, "the rate limit error", func() bool { return feed.LastError() != nil })
	time.Sleep(300 * time.Millisecond)
	if n := v.conns.Load(); n != 1 {
		t.Fatalf("a rate limited feed must wait MaxBackoff, got %d connections", n)
	}
}
