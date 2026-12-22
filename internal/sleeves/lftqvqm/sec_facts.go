package lftqvqm

import (
	"math"
	"sort"
	"strings"
	"time"
)

type factQuery struct {
	namespace string
	tag       string
	unit      string
	asOfDate  string
}

func isPeriodicForm(form string) bool {
	switch strings.ToUpper(strings.TrimSpace(form)) {
	case "10-K", "10-Q", "10-K/A", "10-Q/A":
		return true
	default:
		return false
	}
}

func formPriority(form string) int {
	switch strings.ToUpper(strings.TrimSpace(form)) {
	case "10-K/A":
		return 4
	case "10-K":
		return 3
	case "10-Q/A":
		return 2
	case "10-Q":
		return 1
	default:
		return 0
	}
}

func daysBetweenDates(startStr, endStr string) (int, bool) {
	s, err1 := time.Parse("2006-01-02", startStr)
	e, err2 := time.Parse("2006-01-02", endStr)
	if err1 != nil || err2 != nil {
		return 0, false
	}
	return int(math.Round(e.Sub(s).Hours() / 24.0)), true
}

func absInt(x int) int {
	if x < 0 {
		return -x
	}
	return x
}

func absDiffDays(a, b string) int {
	d, ok := daysBetweenDates(a, b)
	if !ok {
		return 999999
	}
	return absInt(d)
}

func maxDate(a, b string) string {
	if a >= b {
		return a
	}
	return b
}

func isValidPITEntry(e FactEntry, asOfDate string) bool {
	if !isPeriodicForm(e.Form) || e.Filed == "" || e.Filed > asOfDate || e.End == "" || e.End > asOfDate {
		return false
	}
	return !math.IsNaN(e.Val) && !math.IsInf(e.Val, 0)
}

func isNewerFactEntry(e, prev FactEntry) bool {
	if e.Filed != prev.Filed {
		return e.Filed > prev.Filed
	}
	ep, pp := formPriority(e.Form), formPriority(prev.Form)
	return ep > pp || (ep == pp && e.Accn > prev.Accn)
}

func filterBestPITEntries(entries []FactEntry, asOfDate string) []FactEntry {
	type periodKey struct{ start, end string }
	best := make(map[periodKey]FactEntry)
	for _, e := range entries {
		if !isValidPITEntry(e, asOfDate) {
			continue
		}
		key := periodKey{start: e.Start, end: e.End}
		if prev, exists := best[key]; !exists || isNewerFactEntry(e, prev) {
			best[key] = e
		}
	}
	if len(best) == 0 {
		return nil
	}
	out := make([]FactEntry, 0, len(best))
	for _, e := range best {
		out = append(out, e)
	}
	return out
}

func selectPITFacts(facts CompanyFacts, q factQuery) []FactEntry {
	nsMap, ok := facts.Facts[q.namespace]
	if !ok {
		return nil
	}
	concept, ok := nsMap[q.tag]
	if !ok {
		return nil
	}
	entries, ok := concept.Units[q.unit]
	if !ok || len(entries) == 0 {
		return nil
	}
	out := filterBestPITEntries(entries, q.asOfDate)
	sort.Slice(out, func(i, j int) bool {
		if out[i].End != out[j].End {
			return out[i].End < out[j].End
		}
		if out[i].Start != out[j].Start {
			return out[i].Start < out[j].Start
		}
		return out[i].Filed < out[j].Filed
	})
	return out
}

func latestInstantInWindow(entries []FactEntry, asOfDate string) (FactEntry, bool) {
	var best FactEntry
	found := false
	for _, e := range entries {
		if e.End == "" || e.End > asOfDate {
			continue
		}
		age, ok := daysBetweenDates(e.End, asOfDate)
		if !ok || age < 0 || age > maxPeriodAgeDays {
			continue
		}
		if !found || e.End > best.End || (e.End == best.End && e.Filed > best.Filed) {
			best = e
			found = true
		}
	}
	return best, found
}

func latestInstantAtDate(entries []FactEntry, targetEnd string, toleranceDays int) (FactEntry, bool) {
	var best FactEntry
	bestDiff := toleranceDays + 1
	found := false
	for _, e := range entries {
		d, ok := daysBetweenDates(targetEnd, e.End)
		if !ok {
			continue
		}
		ad := absInt(d)
		if ad <= toleranceDays && (!found || ad < bestDiff || (ad == bestDiff && e.Filed > best.Filed)) {
			best, bestDiff, found = e, ad, true
		}
	}
	return best, found
}

func extractInstantMetric(facts CompanyFacts, asOfDate, unit string, candidates [][2]string) PITMetric {
	for _, cand := range candidates {
		entries := selectPITFacts(facts, factQuery{namespace: cand[0], tag: cand[1], unit: unit, asOfDate: asOfDate})
		if len(entries) == 0 {
			continue
		}
		var instants []FactEntry
		for _, e := range entries {
			if e.Start == "" {
				instants = append(instants, e)
			}
		}
		if len(instants) == 0 {
			instants = entries
		}
		if best, ok := latestInstantInWindow(instants, asOfDate); ok {
			return PITMetric{
				Value: best.Val, Valid: true, Tag: cand[0] + ":" + cand[1],
				FlowMode: "INSTANT", Start: best.Start, End: best.End, Filed: best.Filed,
			}
		}
	}
	return PITMetric{}
}
