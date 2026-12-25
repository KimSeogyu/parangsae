package court

import (
	"fmt"
	"time"

	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

const (
	staleTerminalMarkSummary = "stale terminal mark on open position"
	defaultMaxMarkSessions   = 2
)

func judgeRealFillsAndFreshMarks(track string, cfg runtime.RunConfig, res runtime.RunResult) forward.PropositionSummary {
	prop := judgeAccountingAndFills(track, res)
	if !prop.Passed {
		return prop
	}
	if summary, ce := firstStaleTerminalMark(cfg, res); summary != "" {
		prop.Passed = false
		prop.Summary = summary
		prop.Counterexample = ce
	}
	return prop
}

func runEndMicros(res runtime.RunResult) int64 {
	if res.RunEndAvailUs > 0 {
		return res.RunEndAvailUs
	}
	if len(res.EquityCurve) > 0 {
		return res.EquityCurve[len(res.EquityCurve)-1].AvailUs
	}
	return 0
}

func firstStaleTerminalMark(cfg runtime.RunConfig, res runtime.RunResult) (string, string) {
	if len(res.TerminalOpenPositions) == 0 {
		return "", ""
	}
	endUs := runEndMicros(res)
	if endUs <= 0 {
		return "", ""
	}
	barDur := barIntervalDuration(cfg.BarInterval)
	for _, tpm := range res.TerminalOpenPositions {
		if tpm.ZeroBasisEntitlement {
			continue
		}
		if summary, ce := checkTerminalPositionMark(cfg, tpm, endUs, barDur); summary != "" {
			return summary, ce
		}
	}
	return "", ""
}

func checkTerminalPositionMark(cfg runtime.RunConfig, tpm runtime.TerminalPositionMark, endUs int64, barDur time.Duration) (string, string) {
	targetID := tpm.InstrumentID
	markUs := tpm.LastMarkAvailUs
	if !tpm.UnderlyingInstrumentID.IsZero() {
		targetID = tpm.UnderlyingInstrumentID
		markUs = tpm.UnderlyingLastMarkAvailUs
	}
	cal, maxSessions, maxDur := markFreshnessLimits(freshnessQuery{
		cfg: cfg, venueID: tpm.Realm.VenueID, id: targetID, endUs: endUs, barDur: barDur,
	})
	if !cal.Is24x7() && (cfg.BarInterval == "" || cfg.BarInterval == "1d") {
		return checkSessionMarkFreshness(sessionMarkSpec{
			tpm: tpm, cal: cal, markUs: markUs, endUs: endUs, limit: maxSessions,
		})
	}
	return checkDurationMarkFreshness(tpm, markUs, endUs, maxDur)
}

type sessionMarkSpec struct {
	tpm    runtime.TerminalPositionMark
	cal    spec.Calendar
	markUs int64
	endUs  int64
	limit  int
}

func checkSessionMarkFreshness(s sessionMarkSpec) (string, string) {
	tpm, cal, markUs, endUs, limit := s.tpm, s.cal, s.markUs, s.endUs, s.limit
	endDate := cal.TradingDateAt(endUs)
	if markUs <= 0 {
		return staleTerminalMarkSummary, fmt.Sprintf("symbol=%s has no mark in judged window (run_end=%s)", tpm.InstrumentID.String(), endDate.ISO())
	}
	markDate := cal.TradingDateAt(markUs)
	if sessionsBetween(cal, markDate, endDate, limit) > limit {
		if !tpm.UnderlyingInstrumentID.IsZero() {
			return staleTerminalMarkSummary, fmt.Sprintf("symbol=%s underlying=%s last_bar=%s run_end=%s sessions_since_last_bar>%d",
				tpm.InstrumentID.String(), tpm.UnderlyingInstrumentID.String(), markDate.ISO(), endDate.ISO(), limit)
		}
		return staleTerminalMarkSummary, fmt.Sprintf("symbol=%s last_bar=%s run_end=%s sessions_since_last_bar>%d",
			tpm.InstrumentID.String(), markDate.ISO(), endDate.ISO(), limit)
	}
	if !tpm.UnderlyingInstrumentID.IsZero() && tpm.GrantAvailUs > 0 {
		grantDate := cal.TradingDateAt(tpm.GrantAvailUs)
		if sessionsBetween(cal, grantDate, endDate, limit) > limit {
			return "entitlement held without an expiry or exercise record",
				fmt.Sprintf("symbol=%s underlying=%s granted=%s run_end=%s sessions_since_grant>%d",
					tpm.InstrumentID.String(), tpm.UnderlyingInstrumentID.String(), grantDate.ISO(), endDate.ISO(), limit)
		}
	}
	return "", ""
}

func checkDurationMarkFreshness(tpm runtime.TerminalPositionMark, markUs, endUs int64, maxDur time.Duration) (string, string) {
	if markUs <= 0 {
		return staleTerminalMarkSummary, fmt.Sprintf("symbol=%s has no mark in judged window", tpm.InstrumentID.String())
	}
	age := time.Duration(endUs-markUs) * time.Microsecond
	if age > maxDur {
		return staleTerminalMarkSummary, fmt.Sprintf("symbol=%s age=%s > max=%s", tpm.InstrumentID.String(), age, maxDur)
	}
	if !tpm.UnderlyingInstrumentID.IsZero() && tpm.GrantAvailUs > 0 {
		grantAge := time.Duration(endUs-tpm.GrantAvailUs) * time.Microsecond
		if grantAge > maxDur {
			return "entitlement held without an expiry or exercise record",
				fmt.Sprintf("symbol=%s underlying=%s grant_age=%s > max=%s", tpm.InstrumentID.String(), tpm.UnderlyingInstrumentID.String(), grantAge, maxDur)
		}
	}
	return "", ""
}

type freshnessQuery struct {
	cfg     runtime.RunConfig
	venueID spec.VenueID
	id      spec.InstrumentID
	endUs   int64
	barDur  time.Duration
}

func resolveListingFreshness(q freshnessQuery) (string, int, time.Duration) {
	calName := ""
	maxSessions := defaultMaxMarkSessions
	maxDur := 2 * q.barDur
	if q.cfg.Registry == nil || q.cfg.Interner == nil {
		return calName, maxSessions, maxDur
	}
	board, _ := q.cfg.Interner.BoardFor(q.id)
	if listing, err := q.cfg.Registry.ListingAt(q.id, board, q.endUs); err == nil {
		if listing.ExecutionCalendar != "" {
			calName = listing.ExecutionCalendar
		}
		if listing.MaxMarkStalenessSessions > 0 {
			maxSessions = listing.MaxMarkStalenessSessions
		}
		if d, err := time.ParseDuration(listing.MaxMarkStalenessDuration); err == nil && d > maxDur {
			maxDur = d
		}
	}
	if calName == "" {
		if v, err := q.cfg.Registry.Venue(q.venueID); err == nil {
			calName = v.ExecutionCalendar
		}
	}
	return calName, maxSessions, maxDur
}

func markFreshnessLimits(q freshnessQuery) (spec.Calendar, int, time.Duration) {
	calName, maxSessions, maxDur := resolveListingFreshness(q)
	cal, err := spec.CalendarByName(calName)
	if err != nil {
		cal, _ = spec.CalendarByName("24x7")
	}
	return cal, maxSessions, maxDur
}

func sessionsBetween(cal spec.Calendar, from, to timeline.Date, limit int) int {
	if from.IsZero() || to.IsZero() || !from.Before(to) {
		return 0
	}
	n := 0
	for d := from.AddDays(1); !d.After(to) && n <= limit; d = d.AddDays(1) {
		if cal.IsTradingDay(d) {
			n++
		}
	}
	return n
}

func barIntervalDuration(barInterval string) time.Duration {
	switch barInterval {
	case "1m":
		return time.Minute
	case "5m":
		return 5 * time.Minute
	case "15m":
		return 15 * time.Minute
	case "1h":
		return time.Hour
	default:
		return 24 * time.Hour
	}
}
