package lftqvqm

import "sort"

func sortEntriesByEndDesc(sl []FactEntry) {
	sort.Slice(sl, func(i, j int) bool {
		if sl[i].End != sl[j].End {
			return sl[i].End > sl[j].End
		}
		return sl[i].Filed > sl[j].Filed
	})
}

func dedupEntriesByEnd(sl []FactEntry) []FactEntry {
	sortEntriesByEndDesc(sl)
	var out []FactEntry
	for _, e := range sl {
		if len(out) > 0 && absDiffDays(out[len(out)-1].End, e.End) <= 10 {
			continue
		}
		out = append(out, e)
	}
	return out
}

func isWithinAgeWindow(endDate, asOfDate string) bool {
	age, ok := daysBetweenDates(endDate, asOfDate)
	return ok && age >= 0 && age <= maxPeriodAgeDays
}

func buildTTM4QCandidate(qDedup []FactEntry, tag, asOfDate string) (PITMetric, bool) {
	for i := 0; i < len(qDedup); i++ {
		if !isWithinAgeWindow(qDedup[i].End, asOfDate) {
			continue
		}
		chain := []FactEntry{qDedup[i]}
		cur := qDedup[i]
		for j := i + 1; j < len(qDedup) && len(chain) < 4; j++ {
			if gap, ok := daysBetweenDates(qDedup[j].End, cur.End); ok && gap >= 70 && gap <= 115 {
				chain = append(chain, qDedup[j])
				cur = qDedup[j]
			}
		}
		if len(chain) != 4 {
			continue
		}
		sum, maxFiled := 0.0, ""
		for _, ce := range chain {
			sum += ce.Val
			maxFiled = maxDate(maxFiled, ce.Filed)
		}
		return PITMetric{Value: sum, Valid: true, Tag: tag, FlowMode: "TTM_4Q", Start: chain[3].Start, End: chain[0].End, Filed: maxFiled}, true
	}
	return PITMetric{}, false
}

func buildAnnualCandidate(aDedup []FactEntry, tag, asOfDate string) (PITMetric, bool) {
	for _, fy := range aDedup {
		if isWithinAgeWindow(fy.End, asOfDate) {
			return PITMetric{Value: fy.Val, Valid: true, Tag: tag, FlowMode: "ANNUAL_10K", Start: fy.Start, End: fy.End, Filed: fy.Filed}, true
		}
	}
	return PITMetric{}, false
}

func findMatchingFY(aDedup []FactEntry, curStart string) *FactEntry {
	for idx := range aDedup {
		if gap, ok := daysBetweenDates(aDedup[idx].End, curStart); ok && absInt(gap) <= 10 {
			return &aDedup[idx]
		}
	}
	return nil
}

func findMatchingPrevYTD(allYTD []FactEntry, curYTD FactEntry, curDur int, fyStart string) *FactEntry {
	for idx := range allYTD {
		p := &allYTD[idx]
		if p.End >= curYTD.End {
			continue
		}
		pDur, dok := daysBetweenDates(p.Start, p.End)
		if !dok || absInt(pDur-curDur) > 15 {
			continue
		}
		if sGap, sok := daysBetweenDates(fyStart, p.Start); sok && absInt(sGap) <= 10 {
			return p
		}
	}
	return nil
}

func buildYTDBridgeCandidate(allYTD, aDedup []FactEntry, tag, asOfDate string) (PITMetric, bool) {
	for _, curYTD := range allYTD {
		if !isWithinAgeWindow(curYTD.End, asOfDate) {
			continue
		}
		curDur, ok := daysBetweenDates(curYTD.Start, curYTD.End)
		if !ok {
			continue
		}
		fy := findMatchingFY(aDedup, curYTD.Start)
		if fy == nil {
			continue
		}
		prev := findMatchingPrevYTD(allYTD, curYTD, curDur, fy.Start)
		if prev == nil {
			continue
		}
		maxFiled := maxDate(curYTD.Filed, maxDate(fy.Filed, prev.Filed))
		return PITMetric{
			Value: curYTD.Val + fy.Val - prev.Val, Valid: true, Tag: tag,
			FlowMode: "TTM_YTD_BRIDGE", Start: prev.End, End: curYTD.End, Filed: maxFiled,
		}, true
	}
	return PITMetric{}, false
}

func flowModeRank(m string) int {
	switch m {
	case "TTM_4Q":
		return 3
	case "TTM_YTD_BRIDGE":
		return 2
	case "ANNUAL_10K":
		return 1
	default:
		return 0
	}
}

type flowBuckets struct {
	quarters []FactEntry
	annuals  []FactEntry
	ytds     []FactEntry
}

func partitionFlowEntries(entries []FactEntry) flowBuckets {
	var b flowBuckets
	for _, e := range entries {
		dur, ok := daysBetweenDates(e.Start, e.End)
		if e.Start == "" || e.End == "" || !ok {
			continue
		}
		switch {
		case dur >= 70 && dur <= 115:
			b.quarters = append(b.quarters, e)
		case dur >= 340 && dur <= 390:
			b.annuals = append(b.annuals, e)
		case dur >= 150 && dur <= 295:
			b.ytds = append(b.ytds, e)
		}
	}
	return b
}

func pickBestFlowCandidate(candidates []PITMetric) PITMetric {
	if len(candidates) == 0 {
		return PITMetric{}
	}
	best := candidates[0]
	for _, c := range candidates[1:] {
		if c.End > best.End || (c.End == best.End && flowModeRank(c.FlowMode) > flowModeRank(best.FlowMode)) {
			best = c
		}
	}
	return best
}

func extractFlowTTMFromEntries(entries []FactEntry, tag, asOfDate string) PITMetric {
	if len(entries) == 0 {
		return PITMetric{}
	}
	b := partitionFlowEntries(entries)
	qDedup, aDedup := dedupEntriesByEnd(b.quarters), dedupEntriesByEnd(b.annuals)
	allYTD := append(append([]FactEntry(nil), b.quarters...), b.ytds...)
	sortEntriesByEndDesc(allYTD)

	var candidates []PITMetric
	if m, ok := buildTTM4QCandidate(qDedup, tag, asOfDate); ok {
		candidates = append(candidates, m)
	}
	if m, ok := buildAnnualCandidate(aDedup, tag, asOfDate); ok {
		candidates = append(candidates, m)
	}
	if m, ok := buildYTDBridgeCandidate(allYTD, aDedup, tag, asOfDate); ok {
		candidates = append(candidates, m)
	}
	return pickBestFlowCandidate(candidates)
}

func extractFlowMetric(facts CompanyFacts, asOfDate string, candidates []string) PITMetric {
	for _, tag := range candidates {
		entries := selectPITFacts(facts, factQuery{namespace: "us-gaap", tag: tag, unit: "USD", asOfDate: asOfDate})
		if m := extractFlowTTMFromEntries(entries, "us-gaap:"+tag, asOfDate); m.Valid {
			return m
		}
	}
	return PITMetric{}
}
