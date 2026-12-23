// Package timeline provides bitemporal event streams, dates, and sealed causal observations.
package timeline

import (
	"time"

	inttimeline "github.com/KimSeogyu/parangsae/internal/timeline"
)

const (
	// FactBar identifies a market OHLCV bar fact.
	FactBar FactKind = inttimeline.FactBar

	// FactDisclosure identifies a corporate disclosure fact.
	FactDisclosure FactKind = inttimeline.FactDisclosure

	// FactCorpAction identifies a corporate action fact.
	FactCorpAction FactKind = inttimeline.FactCorpAction

	// FactOrderUpdate identifies an order status update fact.
	FactOrderUpdate FactKind = inttimeline.FactOrderUpdate

	// FactSettlement identifies a cash or position settlement fact.
	FactSettlement FactKind = inttimeline.FactSettlement

	// FactRiskHalt identifies a trading halt or risk event fact.
	FactRiskHalt FactKind = inttimeline.FactRiskHalt

	// FactFundamental identifies a point-in-time fundamental metric fact.
	FactFundamental FactKind = inttimeline.FactFundamental

	// FactSeries identifies a point-in-time macro or reference series fact.
	FactSeries FactKind = inttimeline.FactSeries
)

var (
	// ErrInvalidDate indicates a malformed calendar date string.
	ErrInvalidDate = inttimeline.ErrInvalidDate

	// ErrInvalidTimestamp indicates a non-positive bitemporal timestamp.
	ErrInvalidTimestamp = inttimeline.ErrInvalidTimestamp

	// ErrAcausalTimestamp indicates AvailableTs precedes EventTs.
	ErrAcausalTimestamp = inttimeline.ErrAcausalTimestamp
)

// UtcMicros represents UTC microseconds since the Unix epoch.
type UtcMicros = inttimeline.UtcMicros

// Date represents a calendar date in YYYY-MM-DD form.
type Date = inttimeline.Date

// EventTs marks when an event occurred in market or real-world time.
type EventTs = inttimeline.EventTs

// AvailableTs marks when an event became causally knowable to a strategy.
type AvailableTs = inttimeline.AvailableTs

// ReceivedTs marks when the local system received the event.
type ReceivedTs = inttimeline.ReceivedTs

// DecisionTime marks the causal cutoff of a strategy decision step.
type DecisionTime = inttimeline.DecisionTime

// Timestamps bundles the bitemporal event, available, and received timestamps.
type Timestamps = inttimeline.Timestamps

// FactKind discriminates the payload type stored inside a Fact.
type FactKind = inttimeline.FactKind

// Fact is an immutable timestamped item in a bitemporal event stream.
type Fact = inttimeline.Fact

// Stream stores causally ordered facts for deterministic replay.
type Stream = inttimeline.Stream

// StreamCursor iterates over facts in a Stream up to successive decision times.
type StreamCursor = inttimeline.StreamCursor

// Observation pairs bitemporal timestamps with an immutable payload.
type Observation[T any] = inttimeline.Observation[T]

// Causal seals an observation payload behind its causal availability boundary.
type Causal[T any] = inttimeline.Causal[T]

// MakeDate constructs a normalized calendar Date.
func MakeDate(year int, month time.Month, day int) Date {
	return inttimeline.MakeDate(year, month, day)
}

// ParseDate parses YYYYMMDD or YYYY-MM-DD into a Date.
func ParseDate(raw string) (Date, error) {
	return inttimeline.ParseDate(raw)
}

// DateFromKSTMicros converts UTC microseconds to the KST calendar date.
func DateFromKSTMicros(us UtcMicros) Date {
	return inttimeline.DateFromKSTMicros(us)
}

// DateFromNYMicros converts UTC microseconds to the New York calendar date.
func DateFromNYMicros(us UtcMicros) Date {
	return inttimeline.DateFromNYMicros(us)
}

// NewEventTs wraps UTC microseconds as an EventTs.
func NewEventTs(us UtcMicros) EventTs {
	return inttimeline.NewEventTs(us)
}

// NewAvailableTs wraps UTC microseconds as an AvailableTs.
func NewAvailableTs(us UtcMicros) AvailableTs {
	return inttimeline.NewAvailableTs(us)
}

// NewReceivedTs wraps UTC microseconds as a ReceivedTs.
func NewReceivedTs(us UtcMicros) ReceivedTs {
	return inttimeline.NewReceivedTs(us)
}

// NewDecisionTime wraps UTC microseconds as a DecisionTime.
func NewDecisionTime(us UtcMicros) DecisionTime {
	return inttimeline.NewDecisionTime(us)
}

// NewObservation constructs an Observation with bitemporal timestamps.
func NewObservation[T any](ts Timestamps, value T) Observation[T] {
	return inttimeline.NewObservation(ts, value)
}

// NewStream validates and causally sorts facts into an immutable Stream.
func NewStream(facts []Fact) (*Stream, error) {
	return inttimeline.NewStream(facts)
}
