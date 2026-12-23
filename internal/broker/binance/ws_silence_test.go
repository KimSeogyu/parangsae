package binance

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestFeedReportsRefusedSubscription(t *testing.T) {
	for _, tc := range []struct {
		name  string
		frame string
	}{
		{"error object", `{"error":{"code":2,"msg":"Invalid request: invalid stream"},"id":1}`},
		{"bare code and message", `{"code":2,"msg":"Invalid request: invalid stream"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := &feedVenue{frames: []string{tc.frame}}
			feed, _ := startFeed(t, v, FeedConfig{Venue: VenueSpot, SubscribeTrades: true, InitialBackoff: 5 * time.Millisecond})
			waitUntil(t, "a reconnect", func() bool { return v.conns.Load() >= 2 })
			if err := feed.LastError(); err == nil || !strings.Contains(err.Error(), "invalid stream") {
				t.Fatalf("want the venue's refusal, got %v", err)
			}
		})
	}
}

func TestFeedReconnectsWhenNoMarketDataArrives(t *testing.T) {
	v := &feedVenue{frames: []string{subscribeAckFrame}}
	feed, _ := startFeed(t, v, FeedConfig{Venue: VenueSpot, SubscribeTrades: true, InitialBackoff: 10 * time.Millisecond, IdleTimeout: 50 * time.Millisecond})
	waitUntil(t, "12 connections without a growing delay", func() bool { return v.conns.Load() >= 12 })
	if err := feed.LastError(); !errors.Is(err, ErrFeedIdle) {
		t.Fatalf("want ErrFeedIdle, got %v", err)
	}
}

func TestFeedStaysConnectedWhileMarketDataArrives(t *testing.T) {
	v := &feedVenue{frames: []string{subscribeAckFrame}, every: 20 * time.Millisecond, repeat: spotTradeFrame}
	feed, out := startFeed(t, v, FeedConfig{Venue: VenueSpot, SubscribeTrades: true, InitialBackoff: 5 * time.Millisecond, IdleTimeout: time.Second})
	waitUntil(t, "trades spanning more than the idle timeout", func() bool { return len(out) >= 75 })
	if v.conns.Load() != 1 || feed.LastError() != nil {
		t.Fatalf("active feed must keep one session: connections=%d err=%v", v.conns.Load(), feed.LastError())
	}
}
