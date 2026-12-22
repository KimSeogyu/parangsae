package lftqvqm

func updateFundamentalDates(out *PITFundamental, m PITMetric) {
	if !m.Valid {
		return
	}
	out.LatestFilingDate = maxDate(out.LatestFilingDate, m.Filed)
	out.LatestPeriodEnd = maxDate(out.LatestPeriodEnd, m.End)
}

func extractEBITMetric(facts CompanyFacts, asOfDate string) PITMetric {
	if ebit := extractFlowMetric(facts, asOfDate, []string{"OperatingIncomeLoss"}); ebit.Valid {
		return ebit
	}
	ebt := extractFlowMetric(facts, asOfDate, []string{
		"IncomeLossFromContinuingOperationsBeforeIncomeTaxesExtraordinaryItemsNoncontrollingInterest",
		"IncomeLossFromContinuingOperationsBeforeIncomeTaxesMinorityInterestAndIncomeLossFromEquityMethodInvestments",
	})
	if !ebt.Valid {
		return PITMetric{}
	}
	intExp := extractFlowMetric(facts, asOfDate, []string{"InterestExpense", "InterestExpenseDebt"})
	intVal, tag, filed := 0.0, ebt.Tag+"+InterestExpense(0)", ebt.Filed
	if intExp.Valid && absDiffDays(intExp.End, ebt.End) <= 45 {
		intVal = intExp.Value
		tag = ebt.Tag + "+" + intExp.Tag
		filed = maxDate(filed, intExp.Filed)
	}
	return PITMetric{Value: ebt.Value + intVal, Valid: true, Tag: tag, FlowMode: ebt.FlowMode, Start: ebt.Start, End: ebt.End, Filed: filed}
}

func lookupInstantNear(entries []FactEntry, refEnd, asOfDate string) (FactEntry, bool) {
	if refEnd != "" {
		return latestInstantAtDate(entries, refEnd, 15)
	}
	return latestInstantInWindow(entries, asOfDate)
}

type debtRef struct {
	asOfDate          string
	refEnd            string
	ltIncludesCurrent bool
	firstOnly         bool
}

func sumDebtTagGroup(facts CompanyFacts, tags []string, ref *debtRef, out *PITFundamental) float64 {
	total := 0.0
	for _, tag := range tags {
		entries := selectPITFacts(facts, factQuery{namespace: "us-gaap", tag: tag, unit: "USD", asOfDate: ref.asOfDate})
		if len(entries) == 0 {
			continue
		}
		e, ok := lookupInstantNear(entries, ref.refEnd, ref.asOfDate)
		if !ok || e.Val <= 0 {
			continue
		}
		total += e.Val
		if ref.firstOnly && ref.refEnd == "" {
			ref.refEnd = e.End
		}
		out.LatestFilingDate = maxDate(out.LatestFilingDate, e.Filed)
		out.LatestPeriodEnd = maxDate(out.LatestPeriodEnd, e.End)
		if ref.firstOnly {
			break
		}
	}
	return total
}

func extractShortTermDebt(facts CompanyFacts, ref debtRef, out *PITFundamental) float64 {
	stDirect := extractInstantMetric(facts, ref.asOfDate, "USD", [][2]string{
		{"us-gaap", "DebtCurrent"},
		{"us-gaap", "ShortTermBorrowings"},
	})
	if stDirect.Valid {
		updateFundamentalDates(out, stDirect)
		return stDirect.Value
	}
	stTotal := 0.0
	if !ref.ltIncludesCurrent {
		ref.firstOnly = true
		stTotal += sumDebtTagGroup(facts, []string{"LongTermDebtCurrent", "LongTermDebtAndCapitalLeaseObligationsCurrent"}, &ref, out)
	}
	ref.firstOnly = false
	stTotal += sumDebtTagGroup(facts, []string{"CommercialPaper", "ConvertibleNotesPayableCurrent"}, &ref, out)
	return stTotal
}

func extractDebtMetrics(facts CompanyFacts, asOfDate string, out *PITFundamental) {
	lt := extractInstantMetric(facts, asOfDate, "USD", [][2]string{
		{"us-gaap", "LongTermDebtNoncurrent"},
		{"us-gaap", "LongTermDebt"},
		{"us-gaap", "LongTermDebtAndCapitalLeaseObligations"},
		{"us-gaap", "LongTermDebtAndCapitalLeaseObligationsIncludingCurrentMaturities"},
		{"us-gaap", "ConvertibleLongTermNotesPayable"},
	})
	if lt.Valid {
		out.LongTermDebt = lt.Value
		out.LTIncludesCurrent = lt.Tag == "us-gaap:LongTermDebtAndCapitalLeaseObligationsIncludingCurrentMaturities"
		updateFundamentalDates(out, lt)
	}
	out.ShortTermDebt = extractShortTermDebt(facts, debtRef{asOfDate: asOfDate, refEnd: lt.End, ltIncludesCurrent: out.LTIncludesCurrent}, out)
	if out.LTIncludesCurrent {
		out.TotalDebt = out.LongTermDebt
	} else {
		out.TotalDebt = out.LongTermDebt + out.ShortTermDebt
	}
	if out.TotalDebt < 0 {
		out.TotalDebt = 0
	}
}

func extractCashMetric(facts CompanyFacts, asOfDate string, out *PITFundamental) {
	cashMain := extractInstantMetric(facts, asOfDate, "USD", [][2]string{
		{"us-gaap", "CashAndCashEquivalentsAtCarryingValue"},
	})
	if cashMain.Valid {
		totalCash := cashMain.Value
		for _, extraTag := range []string{"MarketableSecuritiesCurrent", "ShortTermInvestments"} {
			entries := selectPITFacts(facts, factQuery{namespace: "us-gaap", tag: extraTag, unit: "USD", asOfDate: asOfDate})
			if e, ok := latestInstantAtDate(entries, cashMain.End, 15); ok && e.Val > 0 {
				totalCash += e.Val
				break
			}
		}
		out.Cash, out.CashValid = totalCash, true
		updateFundamentalDates(out, cashMain)
		return
	}
	cashCombined := extractInstantMetric(facts, asOfDate, "USD", [][2]string{
		{"us-gaap", "CashCashEquivalentsAndShortTermInvestments"},
	})
	if cashCombined.Valid {
		out.Cash, out.CashValid = cashCombined.Value, true
		updateFundamentalDates(out, cashCombined)
	}
}

func extractSharesMetric(facts CompanyFacts, asOfDate string, out *PITFundamental) {
	shares := extractInstantMetric(facts, asOfDate, "shares", [][2]string{
		{"dei", "EntityCommonStockSharesOutstanding"},
		{"us-gaap", "CommonStockSharesOutstanding"},
	})
	if !shares.Valid {
		entries := selectPITFacts(facts, factQuery{namespace: "us-gaap", tag: "WeightedAverageNumberOfDilutedSharesOutstanding", unit: "shares", asOfDate: asOfDate})
		if best, ok := latestInstantInWindow(entries, asOfDate); ok && best.Val > 0 {
			shares = PITMetric{
				Value: best.Val, Valid: true,
				Tag:      "us-gaap:WeightedAverageNumberOfDilutedSharesOutstanding",
				FlowMode: "WEIGHTED_AVG_LATEST", Start: best.Start, End: best.End, Filed: best.Filed,
			}
		}
	}
	if !shares.Valid || shares.Value <= 0 {
		out.MissingRequired = append(out.MissingRequired, "shares")
		return
	}
	out.Shares, out.SharesValid = shares.Value, true
	out.SharesTag, out.SharesEnd, out.SharesFiled = shares.Tag, shares.End, shares.Filed
	updateFundamentalDates(out, shares)
}

func extractGrossProfitMetric(facts CompanyFacts, asOfDate string, rev PITMetric) PITMetric {
	if gp := extractFlowMetric(facts, asOfDate, []string{"GrossProfit"}); gp.Valid {
		return gp
	}
	if !rev.Valid {
		return PITMetric{}
	}
	cor := extractFlowMetric(facts, asOfDate, []string{"CostOfRevenue", "CostOfGoodsAndServicesSold"})
	if cor.Valid && absDiffDays(cor.End, rev.End) <= 45 {
		return PITMetric{
			Value: rev.Value - cor.Value, Valid: true, Tag: rev.Tag + "-" + cor.Tag,
			FlowMode: rev.FlowMode, Start: rev.Start, End: rev.End, Filed: maxDate(rev.Filed, cor.Filed),
		}
	}
	costExDA := extractFlowMetric(facts, asOfDate, []string{"CostOfGoodsAndServiceExcludingDepreciationDepletionAndAmortization"})
	da := extractFlowMetric(facts, asOfDate, []string{"DepreciationDepletionAndAmortization", "DepreciationAndAmortization"})
	if costExDA.Valid && da.Valid && absDiffDays(costExDA.End, rev.End) <= 45 && absDiffDays(da.End, rev.End) <= 45 {
		return PITMetric{
			Value: rev.Value - (costExDA.Value + da.Value), Valid: true,
			Tag: rev.Tag + "-(" + costExDA.Tag + "+" + da.Tag + ")", FlowMode: rev.FlowMode,
			Start: rev.Start, End: rev.End, Filed: maxDate(rev.Filed, maxDate(costExDA.Filed, da.Filed)),
		}
	}
	return PITMetric{}
}

func ExtractPITFundamental(facts CompanyFacts, c Constituent, asOfDate string, usedPred bool) PITFundamental {
	out := PITFundamental{
		Symbol: c.Symbol, CIK: c.CIK, UsedPredecessorCIK: usedPred,
		GICSSector: c.GICSSector, AsOfDate: asOfDate,
	}
	if ebit := extractEBITMetric(facts, asOfDate); ebit.Valid {
		out.EBIT, out.EBITValid, out.EBITTag, out.EBITFlowMode, out.EBITPeriodEnd = ebit.Value, true, ebit.Tag, ebit.FlowMode, ebit.End
		updateFundamentalDates(&out, ebit)
	} else {
		out.MissingRequired = append(out.MissingRequired, "ebit")
	}
	extractDebtMetrics(facts, asOfDate, &out)
	extractCashMetric(facts, asOfDate, &out)
	extractSharesMetric(facts, asOfDate, &out)

	if assets := extractInstantMetric(facts, asOfDate, "USD", [][2]string{{"us-gaap", "Assets"}}); assets.Valid && assets.Value > 0 {
		out.Assets, out.AssetsValid, out.AssetsPeriodEnd = assets.Value, true, assets.End
		updateFundamentalDates(&out, assets)
	} else {
		out.MissingRequired = append(out.MissingRequired, "assets")
	}
	if liab := extractInstantMetric(facts, asOfDate, "USD", [][2]string{{"us-gaap", "Liabilities"}}); liab.Valid {
		out.Liabilities, out.LiabilitiesValid = liab.Value, true
		updateFundamentalDates(&out, liab)
	}
	if eq := extractInstantMetric(facts, asOfDate, "USD", [][2]string{
		{"us-gaap", "StockholdersEquity"},
		{"us-gaap", "StockholdersEquityIncludingPortionAttributableToNoncontrollingInterest"},
	}); eq.Valid {
		out.Equity, out.EquityValid = eq.Value, true
		updateFundamentalDates(&out, eq)
	}
	rev := extractFlowMetric(facts, asOfDate, []string{
		"RevenueFromContractWithCustomerExcludingAssessedTax", "Revenues",
		"SalesRevenueNet", "SalesRevenueGoodsNet", "RevenuesNetOfInterestExpense",
	})
	if rev.Valid {
		out.Revenue, out.RevenueValid = rev.Value, true
		updateFundamentalDates(&out, rev)
	}
	if gp := extractGrossProfitMetric(facts, asOfDate, rev); gp.Valid {
		out.GrossProfit, out.GrossProfitValid, out.GrossProfitTag = gp.Value, true, gp.Tag
		updateFundamentalDates(&out, gp)
	} else if out.EBITValid {
		out.GPAFallback = true
	}
	if cfo := extractFlowMetric(facts, asOfDate, []string{
		"NetCashProvidedByUsedInOperatingActivities",
		"NetCashProvidedByUsedInOperatingActivitiesContinuingOperations",
	}); cfo.Valid {
		out.CFO, out.CFOValid, out.CFOFlowMode = cfo.Value, true, cfo.FlowMode
		updateFundamentalDates(&out, cfo)
	} else {
		out.MissingRequired = append(out.MissingRequired, "cfo")
	}
	return out
}
