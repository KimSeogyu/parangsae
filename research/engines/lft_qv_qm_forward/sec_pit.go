package lftqvqm

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const (
	defaultSECUserAgent = "ParangsaeQuantResearch/1.0 (research@example.com)"
	secCompanyFactsTmpl = "https://data.sec.gov/api/xbrl/companyfacts/CIK%s.json"
	maxPeriodAgeDays    = 420
)

type SECPITClient struct {
	CacheDir    string
	UserAgent   string
	MaxCacheAge time.Duration
	Limiter     *rateLimiter
	HTTPClient  *http.Client
	MaxRetries  int
}

func NewSECPITClient(cacheDir string, maxCacheAgeDays int, client *http.Client) *SECPITClient {
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	if maxCacheAgeDays <= 0 {
		maxCacheAgeDays = 7
	}
	return &SECPITClient{
		CacheDir:    cacheDir,
		UserAgent:   defaultSECUserAgent,
		MaxCacheAge: time.Duration(maxCacheAgeDays) * 24 * time.Hour,
		Limiter:     newRateLimiter(130 * time.Millisecond),
		HTTPClient:  client,
		MaxRetries:  3,
	}
}

func (c *SECPITClient) FetchCompanyFacts(rawCIK string) (CompanyFacts, bool, error) {
	cik := NormalizeCIK(rawCIK)
	if cik == "" {
		return CompanyFacts{}, false, fmt.Errorf("invalid cik %q", rawCIK)
	}
	cachePath := filepath.Join(c.CacheDir, fmt.Sprintf("CIK%s.json", cik))
	if c.CacheDir != "" {
		if info, err := os.Stat(cachePath); err == nil && time.Since(info.ModTime()) < c.MaxCacheAge {
			raw, readErr := os.ReadFile(cachePath)
			if readErr == nil && len(raw) > 0 {
				var facts CompanyFacts
				if json.Unmarshal(raw, &facts) == nil {
					return facts, true, nil
				}
			}
		}
	}

	urlStr := fmt.Sprintf(secCompanyFactsTmpl, cik)
	maxRetries := c.MaxRetries
	if maxRetries <= 0 {
		maxRetries = 3
	}
	var lastErr error
	for attempt := 0; attempt < maxRetries; attempt++ {
		if attempt > 0 {
			backoff := time.Duration(600*(1<<uint(attempt-1))) * time.Millisecond
			time.Sleep(backoff)
		}
		c.Limiter.Wait()

		req, err := http.NewRequest(http.MethodGet, urlStr, nil)
		if err != nil {
			return CompanyFacts{}, false, err
		}
		req.Header.Set("User-Agent", c.UserAgent)
		req.Header.Set("Accept", "application/json")

		resp, err := c.HTTPClient.Do(req)
		if err != nil {
			lastErr = err
			continue
		}
		body, readErr := io.ReadAll(resp.Body)
		resp.Body.Close()
		if readErr != nil {
			lastErr = readErr
			continue
		}
		if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 {
			lastErr = fmt.Errorf("sec CIK%s HTTP %d", cik, resp.StatusCode)
			continue
		}
		if resp.StatusCode != http.StatusOK {
			return CompanyFacts{}, false, fmt.Errorf("sec CIK%s HTTP %d", cik, resp.StatusCode)
		}

		var facts CompanyFacts
		if err := json.Unmarshal(body, &facts); err != nil {
			return CompanyFacts{}, false, fmt.Errorf("sec CIK%s json decode: %w", cik, err)
		}
		if c.CacheDir != "" {
			if err := os.MkdirAll(c.CacheDir, 0o755); err != nil {
				return CompanyFacts{}, false, err
			}
			tmpFile, err := os.CreateTemp(c.CacheDir, fmt.Sprintf("CIK%s.*.tmp", cik))
			if err != nil {
				return CompanyFacts{}, false, err
			}
			tmp := tmpFile.Name()
			if _, err := tmpFile.Write(body); err != nil {
				tmpFile.Close()
				os.Remove(tmp)
				return CompanyFacts{}, false, err
			}
			if err := tmpFile.Close(); err != nil {
				os.Remove(tmp)
				return CompanyFacts{}, false, err
			}
			if err := os.Rename(tmp, cachePath); err != nil {
				os.Remove(tmp)
				return CompanyFacts{}, false, err
			}
		}
		return facts, false, nil
	}
	if lastErr == nil {
		lastErr = errors.New("sec fetch failed")
	}
	return CompanyFacts{}, false, lastErr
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

func selectPITFacts(facts CompanyFacts, namespace, tag, unit, asOfDate string) []FactEntry {
	nsMap, ok := facts.Facts[namespace]
	if !ok {
		return nil
	}
	concept, ok := nsMap[tag]
	if !ok {
		return nil
	}
	entries, ok := concept.Units[unit]
	if !ok || len(entries) == 0 {
		return nil
	}

	type periodKey struct {
		start string
		end   string
	}
	best := make(map[periodKey]FactEntry)
	for _, e := range entries {
		if !isPeriodicForm(e.Form) {
			continue
		}
		if e.Filed == "" || e.Filed > asOfDate {
			continue
		}
		if e.End == "" || e.End > asOfDate {
			continue
		}
		if math.IsNaN(e.Val) || math.IsInf(e.Val, 0) {
			continue
		}
		key := periodKey{start: e.Start, end: e.End}
		prev, exists := best[key]
		if !exists {
			best[key] = e
			continue
		}
		if e.Filed > prev.Filed {
			best[key] = e
			continue
		}
		if e.Filed == prev.Filed {
			ep := formPriority(e.Form)
			pp := formPriority(prev.Form)
			if ep > pp || (ep == pp && e.Accn > prev.Accn) {
				best[key] = e
			}
		}
	}

	if len(best) == 0 {
		return nil
	}
	out := make([]FactEntry, 0, len(best))
	for _, e := range best {
		out = append(out, e)
	}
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

func latestInstantInWindow(entries []FactEntry, asOfDate string, maxAgeDays int) (FactEntry, bool) {
	var best FactEntry
	found := false
	for _, e := range entries {
		if e.End == "" || e.End > asOfDate {
			continue
		}
		age, ok := daysBetweenDates(e.End, asOfDate)
		if !ok || age < 0 || age > maxAgeDays {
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
		if ad <= toleranceDays {
			if !found || ad < bestDiff || (ad == bestDiff && e.Filed > best.Filed) {
				best = e
				bestDiff = ad
				found = true
			}
		}
	}
	return best, found
}

func extractInstantMetric(facts CompanyFacts, asOfDate string, unit string, candidates [][2]string) PITMetric {
	for _, cand := range candidates {
		entries := selectPITFacts(facts, cand[0], cand[1], unit, asOfDate)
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
		best, ok := latestInstantInWindow(instants, asOfDate, maxPeriodAgeDays)
		if ok {
			return PITMetric{
				Value:    best.Val,
				Valid:    true,
				Tag:      cand[0] + ":" + cand[1],
				FlowMode: "INSTANT",
				Start:    best.Start,
				End:      best.End,
				Filed:    best.Filed,
			}
		}
	}
	return PITMetric{}
}

func extractFlowTTMFromEntries(entries []FactEntry, tag, asOfDate string) PITMetric {
	if len(entries) == 0 {
		return PITMetric{}
	}
	var quarters []FactEntry
	var annuals []FactEntry
	var ytds []FactEntry

	for _, e := range entries {
		if e.Start == "" || e.End == "" {
			continue
		}
		dur, ok := daysBetweenDates(e.Start, e.End)
		if !ok {
			continue
		}
		if dur >= 70 && dur <= 115 {
			quarters = append(quarters, e)
		} else if dur >= 340 && dur <= 390 {
			annuals = append(annuals, e)
		} else if dur >= 150 && dur <= 295 {
			ytds = append(ytds, e)
		}
	}

	sortByEndDesc := func(sl []FactEntry) {
		sort.Slice(sl, func(i, j int) bool {
			if sl[i].End != sl[j].End {
				return sl[i].End > sl[j].End
			}
			return sl[i].Filed > sl[j].Filed
		})
	}
	dedupByEnd := func(sl []FactEntry) []FactEntry {
		sortByEndDesc(sl)
		var out []FactEntry
		for _, e := range sl {
			if len(out) > 0 && absDiffDays(out[len(out)-1].End, e.End) <= 10 {
				continue
			}
			out = append(out, e)
		}
		return out
	}

	qDedup := dedupByEnd(quarters)
	aDedup := dedupByEnd(annuals)

	var candidates []PITMetric

	for i := 0; i < len(qDedup); i++ {
		age, ok := daysBetweenDates(qDedup[i].End, asOfDate)
		if !ok || age < 0 || age > maxPeriodAgeDays {
			continue
		}
		chain := []FactEntry{qDedup[i]}
		cur := qDedup[i]
		for j := i + 1; j < len(qDedup) && len(chain) < 4; j++ {
			gap, ok := daysBetweenDates(qDedup[j].End, cur.End)
			if ok && gap >= 70 && gap <= 115 {
				chain = append(chain, qDedup[j])
				cur = qDedup[j]
			}
		}
		if len(chain) == 4 {
			sum := 0.0
			maxFiled := ""
			for _, ce := range chain {
				sum += ce.Val
				if ce.Filed > maxFiled {
					maxFiled = ce.Filed
				}
			}
			candidates = append(candidates, PITMetric{
				Value:    sum,
				Valid:    true,
				Tag:      tag,
				FlowMode: "TTM_4Q",
				Start:    chain[3].Start,
				End:      chain[0].End,
				Filed:    maxFiled,
			})
			break
		}
	}

	allYTD := make([]FactEntry, 0, len(quarters)+len(ytds))
	allYTD = append(allYTD, quarters...)
	allYTD = append(allYTD, ytds...)
	sortByEndDesc(allYTD)

	for _, fy := range aDedup {
		age, ok := daysBetweenDates(fy.End, asOfDate)
		if !ok || age < 0 || age > maxPeriodAgeDays {
			continue
		}
		candidates = append(candidates, PITMetric{
			Value:    fy.Val,
			Valid:    true,
			Tag:      tag,
			FlowMode: "ANNUAL_10K",
			Start:    fy.Start,
			End:      fy.End,
			Filed:    fy.Filed,
		})
		break
	}

	for _, curYTD := range allYTD {
		age, ok := daysBetweenDates(curYTD.End, asOfDate)
		if !ok || age < 0 || age > maxPeriodAgeDays {
			continue
		}
		curDur, ok := daysBetweenDates(curYTD.Start, curYTD.End)
		if !ok {
			continue
		}
		var matchedFY *FactEntry
		for idx := range aDedup {
			gap, gok := daysBetweenDates(aDedup[idx].End, curYTD.Start)
			if gok && absInt(gap) <= 10 {
				matchedFY = &aDedup[idx]
				break
			}
		}
		if matchedFY == nil {
			continue
		}
		var matchedPrevYTD *FactEntry
		for idx := range allYTD {
			p := &allYTD[idx]
			if p.End >= curYTD.End {
				continue
			}
			pDur, dok := daysBetweenDates(p.Start, p.End)
			if !dok || absInt(pDur-curDur) > 15 {
				continue
			}
			sGap, sok := daysBetweenDates(matchedFY.Start, p.Start)
			if sok && absInt(sGap) <= 10 {
				matchedPrevYTD = p
				break
			}
		}
		if matchedPrevYTD == nil {
			continue
		}
		maxFiled := curYTD.Filed
		if matchedFY.Filed > maxFiled {
			maxFiled = matchedFY.Filed
		}
		if matchedPrevYTD.Filed > maxFiled {
			maxFiled = matchedPrevYTD.Filed
		}
		candidates = append(candidates, PITMetric{
			Value:    curYTD.Val + matchedFY.Val - matchedPrevYTD.Val,
			Valid:    true,
			Tag:      tag,
			FlowMode: "TTM_YTD_BRIDGE",
			Start:    matchedPrevYTD.End,
			End:      curYTD.End,
			Filed:    maxFiled,
		})
		break
	}

	if len(candidates) == 0 {
		return PITMetric{}
	}
	modeRank := func(m string) int {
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
	best := candidates[0]
	for _, c := range candidates[1:] {
		if c.End > best.End || (c.End == best.End && modeRank(c.FlowMode) > modeRank(best.FlowMode)) {
			best = c
		}
	}
	return best
}

func absDiffDays(a, b string) int {
	d, ok := daysBetweenDates(a, b)
	if !ok {
		return 999999
	}
	return absInt(d)
}

func extractFlowMetric(facts CompanyFacts, asOfDate string, candidates []string) PITMetric {
	for _, tag := range candidates {
		entries := selectPITFacts(facts, "us-gaap", tag, "USD", asOfDate)
		m := extractFlowTTMFromEntries(entries, "us-gaap:"+tag, asOfDate)
		if m.Valid {
			return m
		}
	}
	return PITMetric{}
}

func maxDate(a, b string) string {
	if a >= b {
		return a
	}
	return b
}

func ExtractPITFundamental(facts CompanyFacts, c Constituent, asOfDate string, usedPred bool) PITFundamental {
	out := PITFundamental{
		Symbol:             c.Symbol,
		CIK:                c.CIK,
		UsedPredecessorCIK: usedPred,
		GICSSector:         c.GICSSector,
		AsOfDate:           asOfDate,
	}

	updateDates := func(m PITMetric) {
		if !m.Valid {
			return
		}
		out.LatestFilingDate = maxDate(out.LatestFilingDate, m.Filed)
		out.LatestPeriodEnd = maxDate(out.LatestPeriodEnd, m.End)
	}

	ebit := extractFlowMetric(facts, asOfDate, []string{"OperatingIncomeLoss"})
	if !ebit.Valid {
		ebt := extractFlowMetric(facts, asOfDate, []string{
			"IncomeLossFromContinuingOperationsBeforeIncomeTaxesExtraordinaryItemsNoncontrollingInterest",
			"IncomeLossFromContinuingOperationsBeforeIncomeTaxesMinorityInterestAndIncomeLossFromEquityMethodInvestments",
		})
		if ebt.Valid {
			intExp := extractFlowMetric(facts, asOfDate, []string{"InterestExpense", "InterestExpenseDebt"})
			intVal := 0.0
			tag := ebt.Tag + "+InterestExpense(0)"
			filed := ebt.Filed
			if intExp.Valid && absDiffDays(intExp.End, ebt.End) <= 45 {
				intVal = intExp.Value
				tag = ebt.Tag + "+" + intExp.Tag
				filed = maxDate(filed, intExp.Filed)
			}
			ebit = PITMetric{
				Value:    ebt.Value + intVal,
				Valid:    true,
				Tag:      tag,
				FlowMode: ebt.FlowMode,
				Start:    ebt.Start,
				End:      ebt.End,
				Filed:    filed,
			}
		}
	}
	if ebit.Valid {
		out.EBIT = ebit.Value
		out.EBITValid = true
		out.EBITTag = ebit.Tag
		out.EBITFlowMode = ebit.FlowMode
		out.EBITPeriodEnd = ebit.End
		updateDates(ebit)
	} else {
		out.MissingRequired = append(out.MissingRequired, "ebit")
	}

	ltTags := [][2]string{
		{"us-gaap", "LongTermDebtNoncurrent"},
		{"us-gaap", "LongTermDebt"},
		{"us-gaap", "LongTermDebtAndCapitalLeaseObligations"},
		{"us-gaap", "LongTermDebtAndCapitalLeaseObligationsIncludingCurrentMaturities"},
		{"us-gaap", "ConvertibleLongTermNotesPayable"},
	}
	lt := extractInstantMetric(facts, asOfDate, "USD", ltTags)
	if lt.Valid {
		out.LongTermDebt = lt.Value
		if lt.Tag == "us-gaap:LongTermDebtAndCapitalLeaseObligationsIncludingCurrentMaturities" {
			out.LTIncludesCurrent = true
		}
		updateDates(lt)
	}

	stDirect := extractInstantMetric(facts, asOfDate, "USD", [][2]string{
		{"us-gaap", "DebtCurrent"},
		{"us-gaap", "ShortTermBorrowings"},
	})
	stTotal := 0.0
	if stDirect.Valid {
		stTotal = stDirect.Value
		updateDates(stDirect)
	} else {
		refEnd := lt.End
		var parts []string
		if !out.LTIncludesCurrent {
			parts = append(parts, "LongTermDebtCurrent", "LongTermDebtAndCapitalLeaseObligationsCurrent")
		}
		pickedCurrent := false
		for _, tag := range parts {
			if pickedCurrent {
				break
			}
			entries := selectPITFacts(facts, "us-gaap", tag, "USD", asOfDate)
			if len(entries) == 0 {
				continue
			}
			var e FactEntry
			var ok bool
			if refEnd != "" {
				e, ok = latestInstantAtDate(entries, refEnd, 15)
			} else {
				e, ok = latestInstantInWindow(entries, asOfDate, maxPeriodAgeDays)
			}
			if ok && e.Val > 0 {
				stTotal += e.Val
				pickedCurrent = true
				if refEnd == "" {
					refEnd = e.End
				}
				out.LatestFilingDate = maxDate(out.LatestFilingDate, e.Filed)
				out.LatestPeriodEnd = maxDate(out.LatestPeriodEnd, e.End)
			}
		}
		for _, tag := range []string{"CommercialPaper", "ConvertibleNotesPayableCurrent"} {
			entries := selectPITFacts(facts, "us-gaap", tag, "USD", asOfDate)
			if len(entries) == 0 {
				continue
			}
			var e FactEntry
			var ok bool
			if refEnd != "" {
				e, ok = latestInstantAtDate(entries, refEnd, 15)
			} else {
				e, ok = latestInstantInWindow(entries, asOfDate, maxPeriodAgeDays)
			}
			if ok && e.Val > 0 {
				stTotal += e.Val
				out.LatestFilingDate = maxDate(out.LatestFilingDate, e.Filed)
				out.LatestPeriodEnd = maxDate(out.LatestPeriodEnd, e.End)
			}
		}
	}
	out.ShortTermDebt = stTotal
	if out.LTIncludesCurrent {
		out.TotalDebt = out.LongTermDebt
	} else {
		out.TotalDebt = out.LongTermDebt + out.ShortTermDebt
	}
	if out.TotalDebt < 0 {
		out.TotalDebt = 0
	}

	cashMain := extractInstantMetric(facts, asOfDate, "USD", [][2]string{
		{"us-gaap", "CashAndCashEquivalentsAtCarryingValue"},
	})
	if cashMain.Valid {
		totalCash := cashMain.Value
		for _, extraTag := range []string{"MarketableSecuritiesCurrent", "ShortTermInvestments"} {
			entries := selectPITFacts(facts, "us-gaap", extraTag, "USD", asOfDate)
			if e, ok := latestInstantAtDate(entries, cashMain.End, 15); ok && e.Val > 0 {
				totalCash += e.Val
				break
			}
		}
		out.Cash = totalCash
		out.CashValid = true
		updateDates(cashMain)
	} else {
		cashCombined := extractInstantMetric(facts, asOfDate, "USD", [][2]string{
			{"us-gaap", "CashCashEquivalentsAndShortTermInvestments"},
		})
		if cashCombined.Valid {
			out.Cash = cashCombined.Value
			out.CashValid = true
			updateDates(cashCombined)
		}
	}

	shares := extractInstantMetric(facts, asOfDate, "shares", [][2]string{
		{"dei", "EntityCommonStockSharesOutstanding"},
		{"us-gaap", "CommonStockSharesOutstanding"},
	})
	if !shares.Valid {
		entries := selectPITFacts(facts, "us-gaap", "WeightedAverageNumberOfDilutedSharesOutstanding", "shares", asOfDate)
		if best, ok := latestInstantInWindow(entries, asOfDate, maxPeriodAgeDays); ok && best.Val > 0 {
			shares = PITMetric{
				Value:    best.Val,
				Valid:    true,
				Tag:      "us-gaap:WeightedAverageNumberOfDilutedSharesOutstanding",
				FlowMode: "WEIGHTED_AVG_LATEST",
				Start:    best.Start,
				End:      best.End,
				Filed:    best.Filed,
			}
		}
	}
	if shares.Valid && shares.Value > 0 {
		out.Shares = shares.Value
		out.SharesValid = true
		out.SharesTag = shares.Tag
		out.SharesEnd = shares.End
		out.SharesFiled = shares.Filed
		updateDates(shares)
	} else {
		out.MissingRequired = append(out.MissingRequired, "shares")
	}

	assets := extractInstantMetric(facts, asOfDate, "USD", [][2]string{
		{"us-gaap", "Assets"},
	})
	if assets.Valid && assets.Value > 0 {
		out.Assets = assets.Value
		out.AssetsValid = true
		out.AssetsPeriodEnd = assets.End
		updateDates(assets)
	} else {
		out.MissingRequired = append(out.MissingRequired, "assets")
	}

	liab := extractInstantMetric(facts, asOfDate, "USD", [][2]string{
		{"us-gaap", "Liabilities"},
	})
	if liab.Valid {
		out.Liabilities = liab.Value
		out.LiabilitiesValid = true
		updateDates(liab)
	}

	eq := extractInstantMetric(facts, asOfDate, "USD", [][2]string{
		{"us-gaap", "StockholdersEquity"},
		{"us-gaap", "StockholdersEquityIncludingPortionAttributableToNoncontrollingInterest"},
	})
	if eq.Valid {
		out.Equity = eq.Value
		out.EquityValid = true
		updateDates(eq)
	}

	rev := extractFlowMetric(facts, asOfDate, []string{
		"RevenueFromContractWithCustomerExcludingAssessedTax",
		"Revenues",
		"SalesRevenueNet",
		"SalesRevenueGoodsNet",
		"RevenuesNetOfInterestExpense",
	})
	if rev.Valid {
		out.Revenue = rev.Value
		out.RevenueValid = true
		updateDates(rev)
	}

	gp := extractFlowMetric(facts, asOfDate, []string{"GrossProfit"})
	if !gp.Valid && rev.Valid {
		cor := extractFlowMetric(facts, asOfDate, []string{"CostOfRevenue", "CostOfGoodsAndServicesSold"})
		if cor.Valid && absDiffDays(cor.End, rev.End) <= 45 {
			gp = PITMetric{
				Value:    rev.Value - cor.Value,
				Valid:    true,
				Tag:      rev.Tag + "-" + cor.Tag,
				FlowMode: rev.FlowMode,
				Start:    rev.Start,
				End:      rev.End,
				Filed:    maxDate(rev.Filed, cor.Filed),
			}
		} else {
			costExDA := extractFlowMetric(facts, asOfDate, []string{"CostOfGoodsAndServiceExcludingDepreciationDepletionAndAmortization"})
			da := extractFlowMetric(facts, asOfDate, []string{"DepreciationDepletionAndAmortization", "DepreciationAndAmortization"})
			if costExDA.Valid && da.Valid && absDiffDays(costExDA.End, rev.End) <= 45 && absDiffDays(da.End, rev.End) <= 45 {
				gp = PITMetric{
					Value:    rev.Value - (costExDA.Value + da.Value),
					Valid:    true,
					Tag:      rev.Tag + "-(" + costExDA.Tag + "+" + da.Tag + ")",
					FlowMode: rev.FlowMode,
					Start:    rev.Start,
					End:      rev.End,
					Filed:    maxDate(rev.Filed, maxDate(costExDA.Filed, da.Filed)),
				}
			}
		}
	}
	if gp.Valid {
		out.GrossProfit = gp.Value
		out.GrossProfitValid = true
		out.GrossProfitTag = gp.Tag
		updateDates(gp)
	} else if out.EBITValid {
		out.GPAFallback = true
	}

	cfo := extractFlowMetric(facts, asOfDate, []string{
		"NetCashProvidedByUsedInOperatingActivities",
		"NetCashProvidedByUsedInOperatingActivitiesContinuingOperations",
	})
	if cfo.Valid {
		out.CFO = cfo.Value
		out.CFOValid = true
		out.CFOFlowMode = cfo.FlowMode
		updateDates(cfo)
	} else {
		out.MissingRequired = append(out.MissingRequired, "cfo")
	}

	return out
}

func HasUsableCoreFacts(f PITFundamental) bool {
	return f.EBITValid && f.AssetsValid && f.Assets > 0
}

func AdjustSharesForSplits(f PITFundamental, splits []SplitEvent, asOfDate string) (PITFundamental, float64) {
	if !f.SharesValid || f.Shares <= 0 || f.SharesEnd == "" || len(splits) == 0 {
		return f, 1.0
	}
	factor := 1.0
	for _, s := range splits {
		if s.Numerator <= 0 || s.Denominator <= 0 || s.Date == "" {
			continue
		}
		if s.Date > f.SharesEnd && s.Date <= asOfDate {
			factor *= s.Numerator / s.Denominator
		}
	}
	if math.Abs(factor-1.0) > 1e-9 && factor > 0 {
		f.Shares *= factor
		f.SplitFactor = factor
		return f, factor
	}
	f.SplitFactor = 1.0
	return f, 1.0
}
