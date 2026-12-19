package f1_pension_rebal_forward

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func zeroBook() BookState {
	shares := make(map[string]float64, len(TradeSymbols))
	for _, s := range TradeSymbols {
		shares[s] = 0.0
	}
	return BookState{
		Equity: 1.0,
		Cash:   1.0,
		Shares: shares,
	}
}

func cloneBook(b BookState) (BookState, error) {
	if !isFinitePos(b.Equity) {
		return BookState{}, fmt.Errorf("non-positive persisted book equity: %.12f", b.Equity)
	}
	shares := make(map[string]float64, len(TradeSymbols))
	for _, s := range TradeSymbols {
		shares[s] = b.Shares[s]
	}
	return BookState{
		Equity: b.Equity,
		Cash:   b.Cash,
		Shares: shares,
	}, nil
}

func stepBookBar(ms *MarketSeries, t int, book *BookState, pendingWeights map[string]float64, costBpsRT float64) (float64, float64, error) {
	oneWayCost := (costBpsRT / 2.0) / 10000.0
	equityPrev := book.Equity

	overnightPnL := 0.0
	if t > 0 {
		for _, s := range TradeSymbols {
			idx := ms.SymIndex[s]
			sh := book.Shares[s]
			if sh != 0.0 {
				overnightPnL += sh * (ms.AdjOpen[idx][t] - ms.AdjClose[idx][t-1])
			}
		}
	}

	equityOpen := book.Cash
	for _, s := range TradeSymbols {
		idx := ms.SymIndex[s]
		sh := book.Shares[s]
		if sh != 0.0 {
			equityOpen += sh * ms.AdjOpen[idx][t]
		}
	}
	maxErr := math.Abs(equityOpen - (equityPrev + overnightPnL))
	if !isFinitePos(equityOpen) {
		return 0.0, maxErr, fmt.Errorf("non-positive open equity %.12f on %s", equityOpen, ms.Dates[t])
	}

	tradedNotional := 0.0
	tradeCost := 0.0
	if pendingWeights != nil {
		for _, s := range TradeSymbols {
			idx := ms.SymIndex[s]
			targetVal := pendingWeights[s] * equityOpen
			curVal := book.Shares[s] * ms.AdjOpen[idx][t]
			deltaVal := targetVal - curVal
			if deltaVal != 0.0 {
				book.Shares[s] += deltaVal / ms.AdjOpen[idx][t]
				book.Cash -= deltaVal
				tradedNotional += math.Abs(deltaVal)
			}
		}
		tradeCost = tradedNotional * oneWayCost
		book.Cash -= tradeCost
	}
	turnover := tradedNotional / equityOpen

	equityPostOpen := book.Cash
	grossNotional := 0.0
	for _, s := range TradeSymbols {
		idx := ms.SymIndex[s]
		posVal := book.Shares[s] * ms.AdjOpen[idx][t]
		equityPostOpen += posVal
		grossNotional += math.Abs(posVal)
	}
	if !isFinitePos(equityPostOpen) {
		return turnover, maxErr, fmt.Errorf("non-positive post-open equity %.12f on %s", equityPostOpen, ms.Dates[t])
	}
	if postErr := math.Abs(equityPostOpen - (equityOpen - tradeCost)); postErr > maxErr {
		maxErr = postErr
	}

	idleCash := math.Max(0.0, equityPostOpen-grossNotional)
	rfIncome := idleCash * ms.RfDaily[t]
	book.Cash += rfIncome

	intradayPnL := 0.0
	equityClose := book.Cash
	for _, s := range TradeSymbols {
		idx := ms.SymIndex[s]
		sh := book.Shares[s]
		if sh != 0.0 {
			intradayPnL += sh * (ms.AdjClose[idx][t] - ms.AdjOpen[idx][t])
			equityClose += sh * ms.AdjClose[idx][t]
		}
	}
	if !isFinitePos(equityClose) {
		return turnover, maxErr, fmt.Errorf("non-positive close equity %.12f on %s", equityClose, ms.Dates[t])
	}
	expectedClose := equityPrev + overnightPnL - tradeCost + rfIncome + intradayPnL
	if closeErr := math.Abs(equityClose - expectedClose); closeErr > maxErr {
		maxErr = closeErr
	}

	book.Equity = equityClose
	return turnover, maxErr, nil
}

func BuildLiveForwardSnapshot(
	ms *MarketSeries,
	asOfDate string,
	asOfUTC time.Time,
	moduleDir string,
	priorRows []ForwardLedgerRow,
) (ForwardLedgerRow, error) {
	if len(ms.Dates) == 0 {
		return ForwardLedgerRow{}, errors.New("empty market series")
	}
	spyIdx, ok := ms.SymIndex["SPY"]
	if !ok {
		return ForwardLedgerRow{}, errors.New("missing SPY in market series")
	}
	lastIdx := len(ms.Dates) - 1
	sig, err := EvaluateF1AtClose(ms, lastIdx)
	if err != nil {
		return ForwardLedgerRow{}, err
	}
	srcHashes, combHash, err := ComputeSourceHashes(moduleDir)
	if err != nil {
		return ForwardLedgerRow{}, err
	}

	row := ForwardLedgerRow{
		Strategy:             StrategyName,
		AsOfDate:             asOfDate,
		LastMarketBarDate:    sig.LastBarDate,
		GeneratedAtUTC:       asOfUTC.UTC().Format(time.RFC3339),
		ForwardPaperDay:      len(priorRows),
		StepDays:             0,
		TargetWeights:        sig.TargetWeights,
		GrossExposure:        sig.GrossExposure,
		CashWeight:           sig.CashWeight,
		ActiveWindow:         sig.ActiveWindow,
		Triggered:            sig.Triggered,
		NextTradingDay:       sig.NextTradingDay,
		TDToMonthEnd:         sig.TDToMonthEnd,
		TDFromMonthStart:     sig.TDFromMonthStart,
		RebalMonth:           sig.RebalMonth,
		MTDSpread:            sig.MTDSpread,
		Sigma20d:             sig.Sigma20d,
		SignalZ:              sig.SignalZ,
		EngineSourceSHA256:   srcHashes,
		CombinedSourceSHA256: combHash,
	}

	if len(priorRows) == 0 {
		row.Equity4bp = 1.0
		row.Equity10bp = 1.0
		row.Equity20bp = 1.0
		row.RfCumEquity = 1.0
		row.SPYCumEquity = 1.0
		row.Book4bp = zeroBook()
		row.Book10bp = zeroBook()
		row.Book20bp = zeroBook()
		return row, nil
	}

	prior := priorRows[len(priorRows)-1]
	b4, err := cloneBook(prior.Book4bp)
	if err != nil {
		return ForwardLedgerRow{}, fmt.Errorf("book_4bp: %w", err)
	}
	b10, err := cloneBook(prior.Book10bp)
	if err != nil {
		return ForwardLedgerRow{}, fmt.Errorf("book_10bp: %w", err)
	}
	b20, err := cloneBook(prior.Book20bp)
	if err != nil {
		return ForwardLedgerRow{}, fmt.Errorf("book_20bp: %w", err)
	}
	rfEq := prior.RfCumEquity
	spyEq := prior.SPYCumEquity
	maxErr := prior.MaxConserveErr

	if sig.LastBarDate < prior.LastMarketBarDate {
		return ForwardLedgerRow{}, fmt.Errorf("market bar regression: %s < prior %s", sig.LastBarDate, prior.LastMarketBarDate)
	}

	if sig.LastBarDate == prior.LastMarketBarDate {
		row.Equity4bp = b4.Equity
		row.Equity10bp = b10.Equity
		row.Equity20bp = b20.Equity
		row.RfCumEquity = rfEq
		row.SPYCumEquity = spyEq
		row.Book4bp = b4
		row.Book10bp = b10
		row.Book20bp = b20
		row.MaxConserveErr = maxErr
		row.TargetWeights = prior.TargetWeights
		row.GrossExposure = prior.GrossExposure
		row.CashWeight = prior.CashWeight
		return row, nil
	}

	stepIndices := make([]int, 0)
	for i, d := range ms.Dates {
		if d > prior.LastMarketBarDate && d <= sig.LastBarDate {
			stepIndices = append(stepIndices, i)
		}
	}
	if len(stepIndices) == 0 {
		return ForwardLedgerRow{}, fmt.Errorf("no market bars found between %s and %s", prior.LastMarketBarDate, sig.LastBarDate)
	}

	pending := make(map[string]float64, len(TradeSymbols))
	for _, s := range TradeSymbols {
		pending[s] = prior.TargetWeights[s]
	}

	to4Sum := 0.0
	to10Sum := 0.0
	to20Sum := 0.0
	for k, t := range stepIndices {
		to4, err4, e4 := stepBookBar(ms, t, &b4, pending, 4.0)
		if e4 != nil {
			return ForwardLedgerRow{}, fmt.Errorf("step 4bp: %w", e4)
		}
		to10, err10, e10 := stepBookBar(ms, t, &b10, pending, 10.0)
		if e10 != nil {
			return ForwardLedgerRow{}, fmt.Errorf("step 10bp: %w", e10)
		}
		to20, err20, e20 := stepBookBar(ms, t, &b20, pending, 20.0)
		if e20 != nil {
			return ForwardLedgerRow{}, fmt.Errorf("step 20bp: %w", e20)
		}
		to4Sum += to4
		to10Sum += to10
		to20Sum += to20
		if err4 > maxErr {
			maxErr = err4
		}
		if err10 > maxErr {
			maxErr = err10
		}
		if err20 > maxErr {
			maxErr = err20
		}

		rfEq *= 1.0 + ms.RfDaily[t]
		if t > 0 {
			spyEq *= ms.AdjClose[spyIdx][t] / ms.AdjClose[spyIdx][t-1]
		}

		if k < len(stepIndices)-1 {
			midSig, sErr := EvaluateF1AtClose(ms, t)
			if sErr != nil {
				return ForwardLedgerRow{}, sErr
			}
			pending = midSig.TargetWeights
		}
	}

	row.StepDays = len(stepIndices)
	row.Equity4bp = b4.Equity
	row.Equity10bp = b10.Equity
	row.Equity20bp = b20.Equity
	row.RfCumEquity = rfEq
	row.SPYCumEquity = spyEq
	row.Book4bp = b4
	row.Book10bp = b10
	row.Book20bp = b20
	row.Turnover = to10Sum
	row.Turnover4bp = to4Sum
	row.Turnover10bp = to10Sum
	row.Turnover20bp = to20Sum
	row.MaxConserveErr = maxErr
	return row, nil
}

func ReadForwardLedger(ledgerPath string) ([]ForwardLedgerRow, error) {
	f, err := os.Open(ledgerPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	defer f.Close()

	var rows []ForwardLedgerRow
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var row ForwardLedgerRow
		if err := json.Unmarshal([]byte(line), &row); err != nil {
			return nil, fmt.Errorf("corrupt ledger row: %w", err)
		}
		rows = append(rows, row)
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	return rows, nil
}

func snapshotFilePath(outDir, asOfDate string) string {
	dateTag := strings.ReplaceAll(asOfDate, "-", "_")
	return filepath.Join(outDir, fmt.Sprintf("latest_allocation_%s.json", dateTag))
}

func writeSnapshotIfNeeded(snapPath string, snap ForwardLedgerRow, appended bool) error {
	if !appended {
		if _, err := os.Stat(snapPath); err == nil {
			return nil
		} else if !os.IsNotExist(err) {
			return err
		}
	}
	rawJSON, err := json.MarshalIndent(snap, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(snapPath, append(rawJSON, '\n'), 0o644)
}

func AppendForwardLedgerIdempotent(ledgerPath string, snapshot *ForwardLedgerRow) (bool, error) {
	if snapshot == nil || snapshot.AsOfDate == "" {
		return false, errors.New("snapshot missing as_of_date")
	}
	rows, err := ReadForwardLedger(ledgerPath)
	if err != nil {
		return false, err
	}
	for _, row := range rows {
		if row.AsOfDate == snapshot.AsOfDate {
			*snapshot = row
			return false, nil
		}
	}

	snapshot.ForwardPaperDay = len(rows)
	raw, err := json.Marshal(snapshot)
	if err != nil {
		return false, err
	}
	if err := os.MkdirAll(filepath.Dir(ledgerPath), 0o755); err != nil {
		return false, err
	}
	f, err := os.OpenFile(ledgerPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return false, err
	}
	defer f.Close()
	if _, err := f.Write(append(raw, '\n')); err != nil {
		return false, err
	}
	return true, nil
}

func RunForwardLiveFromMarket(
	ms *MarketSeries,
	outDir string,
	moduleDir string,
	asOfDate string,
	asOfUTC time.Time,
) (ForwardLedgerRow, bool, error) {
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return ForwardLedgerRow{}, false, err
	}
	ledgerPath := filepath.Join(outDir, "forward_ledger.jsonl")
	snapPath := snapshotFilePath(outDir, asOfDate)

	priorRows, err := ReadForwardLedger(ledgerPath)
	if err != nil {
		return ForwardLedgerRow{}, false, err
	}
	for _, row := range priorRows {
		if row.AsOfDate == asOfDate {
			if err := writeSnapshotIfNeeded(snapPath, row, false); err != nil {
				return ForwardLedgerRow{}, false, err
			}
			return row, false, nil
		}
	}

	snap, err := BuildLiveForwardSnapshot(ms, asOfDate, asOfUTC, moduleDir, priorRows)
	if err != nil {
		return ForwardLedgerRow{}, false, err
	}
	appended, err := AppendForwardLedgerIdempotent(ledgerPath, &snap)
	if err != nil {
		return ForwardLedgerRow{}, false, err
	}
	if err := writeSnapshotIfNeeded(snapPath, snap, appended); err != nil {
		return ForwardLedgerRow{}, false, err
	}
	return snap, appended, nil
}

func RunForwardLive(outDir, moduleDir, asOfDate string) (ForwardLedgerRow, bool, error) {
	asOfParsed, err := time.Parse("2006-01-02", asOfDate)
	if err != nil {
		return ForwardLedgerRow{}, false, fmt.Errorf("invalid as-of date %q: %w", asOfDate, err)
	}
	nowUTC := time.Now().UTC()
	asOfUTC := asOfParsed.UTC()
	if asOfDate == nowUTC.Format("2006-01-02") {
		asOfUTC = nowUTC
	} else {
		asOfUTC = asOfUTC.Add(23*time.Hour + 59*time.Minute)
	}

	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return ForwardLedgerRow{}, false, err
	}
	ledgerPath := filepath.Join(outDir, "forward_ledger.jsonl")
	snapPath := snapshotFilePath(outDir, asOfDate)

	priorRows, err := ReadForwardLedger(ledgerPath)
	if err != nil {
		return ForwardLedgerRow{}, false, err
	}
	for _, row := range priorRows {
		if row.AsOfDate == asOfDate {
			if err := writeSnapshotIfNeeded(snapPath, row, false); err != nil {
				return ForwardLedgerRow{}, false, err
			}
			return row, false, nil
		}
	}

	liveCacheDir := filepath.Join(outDir, "live_cache")
	ms, err := FetchAndCacheLiveLookback(liveCacheDir, asOfDate, asOfUTC)
	if err != nil {
		return ForwardLedgerRow{}, false, err
	}
	return RunForwardLiveFromMarket(ms, outDir, moduleDir, asOfDate, asOfUTC)
}
