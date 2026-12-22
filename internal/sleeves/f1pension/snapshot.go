package f1pension

import (
	"errors"
	"fmt"
	"math"
	"time"
)

type ForwardSnapshotInput struct {
	Series    *MarketSeries
	AsOfDate  string
	AsOfUTC   time.Time
	ModuleDir string
	PriorRows []ForwardLedgerRow
}

type bookTriple struct {
	b4  BookState
	b10 BookState
	b20 BookState
}

type stepTotals struct {
	to4    float64
	to10   float64
	to20   float64
	rfEq   float64
	spyEq  float64
	maxErr float64
}

func BuildLiveForwardSnapshot(in ForwardSnapshotInput) (ForwardLedgerRow, error) {
	if len(in.Series.Dates) == 0 {
		return ForwardLedgerRow{}, errors.New("empty market series")
	}
	spyIdx, ok := in.Series.SymIndex["SPY"]
	if !ok {
		return ForwardLedgerRow{}, errors.New("missing SPY in market series")
	}
	sig, err := EvaluateF1AtClose(in.Series, len(in.Series.Dates)-1)
	if err != nil {
		return ForwardLedgerRow{}, err
	}
	srcHashes, combHash, err := ComputeSourceHashes(in.ModuleDir)
	if err != nil {
		return ForwardLedgerRow{}, err
	}
	row := baseForwardRow(in, sig, srcHashes, combHash)
	if len(in.PriorRows) == 0 {
		return initDayZeroRow(row), nil
	}
	return advanceFromPriorRow(in.Series, spyIdx, row, in.PriorRows[len(in.PriorRows)-1])
}

func baseForwardRow(in ForwardSnapshotInput, sig SignalState, srcHashes map[string]string, combHash string) ForwardLedgerRow {
	return ForwardLedgerRow{
		Strategy:             StrategyName,
		AsOfDate:             in.AsOfDate,
		LastMarketBarDate:    sig.LastBarDate,
		GeneratedAtUTC:       in.AsOfUTC.UTC().Format(time.RFC3339),
		ForwardPaperDay:      len(in.PriorRows),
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
}

func initDayZeroRow(row ForwardLedgerRow) ForwardLedgerRow {
	row.Equity4bp = 1.0
	row.Equity10bp = 1.0
	row.Equity20bp = 1.0
	row.RfCumEquity = 1.0
	row.SPYCumEquity = 1.0
	row.Book4bp = zeroBook()
	row.Book10bp = zeroBook()
	row.Book20bp = zeroBook()
	return row
}

func clonePriorBooks(prior ForwardLedgerRow) (bookTriple, error) {
	b4, err := cloneBook(prior.Book4bp)
	if err != nil {
		return bookTriple{}, fmt.Errorf("book_4bp: %w", err)
	}
	b10, err := cloneBook(prior.Book10bp)
	if err != nil {
		return bookTriple{}, fmt.Errorf("book_10bp: %w", err)
	}
	b20, err := cloneBook(prior.Book20bp)
	if err != nil {
		return bookTriple{}, fmt.Errorf("book_20bp: %w", err)
	}
	return bookTriple{b4: b4, b10: b10, b20: b20}, nil
}

func advanceFromPriorRow(ms *MarketSeries, spyIdx int, row, prior ForwardLedgerRow) (ForwardLedgerRow, error) {
	books, err := clonePriorBooks(prior)
	if err != nil {
		return ForwardLedgerRow{}, err
	}
	if row.LastMarketBarDate < prior.LastMarketBarDate {
		return ForwardLedgerRow{}, fmt.Errorf("market bar regression: %s < prior %s", row.LastMarketBarDate, prior.LastMarketBarDate)
	}
	if row.LastMarketBarDate == prior.LastMarketBarDate {
		return copySameBarRow(row, prior, books), nil
	}
	stepIndices := findStepIndices(ms.Dates, prior.LastMarketBarDate, row.LastMarketBarDate)
	if len(stepIndices) == 0 {
		return ForwardLedgerRow{}, fmt.Errorf("no market bars found between %s and %s", prior.LastMarketBarDate, row.LastMarketBarDate)
	}
	totals := stepTotals{rfEq: prior.RfCumEquity, spyEq: prior.SPYCumEquity, maxErr: prior.MaxConserveErr}
	ctx := &bookStepContext{
		ms:      ms,
		spyIdx:  spyIdx,
		pending: appendWeightsCopy(prior.TargetWeights),
		books:   &books,
		totals:  &totals,
	}
	if err := stepAllBooks(ctx, stepIndices); err != nil {
		return ForwardLedgerRow{}, err
	}
	row.StepDays = len(stepIndices)
	row.Equity4bp = books.b4.Equity
	row.Equity10bp = books.b10.Equity
	row.Equity20bp = books.b20.Equity
	row.RfCumEquity = totals.rfEq
	row.SPYCumEquity = totals.spyEq
	row.Book4bp = books.b4
	row.Book10bp = books.b10
	row.Book20bp = books.b20
	row.Turnover = totals.to10
	row.Turnover4bp = totals.to4
	row.Turnover10bp = totals.to10
	row.Turnover20bp = totals.to20
	row.MaxConserveErr = totals.maxErr
	return row, nil
}

func copySameBarRow(row, prior ForwardLedgerRow, books bookTriple) ForwardLedgerRow {
	row.Equity4bp = books.b4.Equity
	row.Equity10bp = books.b10.Equity
	row.Equity20bp = books.b20.Equity
	row.RfCumEquity = prior.RfCumEquity
	row.SPYCumEquity = prior.SPYCumEquity
	row.Book4bp = books.b4
	row.Book10bp = books.b10
	row.Book20bp = books.b20
	row.MaxConserveErr = prior.MaxConserveErr
	row.TargetWeights = prior.TargetWeights
	row.GrossExposure = prior.GrossExposure
	row.CashWeight = prior.CashWeight
	return row
}

func appendWeightsCopy(src map[string]float64) map[string]float64 {
	dst := make(map[string]float64, len(TradeSymbols))
	for _, s := range TradeSymbols {
		dst[s] = src[s]
	}
	return dst
}

func findStepIndices(dates []string, afterDate, upToDate string) []int {
	var out []int
	for i, d := range dates {
		if d > afterDate && d <= upToDate {
			out = append(out, i)
		}
	}
	return out
}

type bookStepContext struct {
	ms      *MarketSeries
	spyIdx  int
	pending map[string]float64
	books   *bookTriple
	totals  *stepTotals
}

func stepAllBooks(ctx *bookStepContext, stepIndices []int) error {
	for k, t := range stepIndices {
		if err := stepSingleDate(ctx, t); err != nil {
			return err
		}
		if k < len(stepIndices)-1 {
			midSig, err := EvaluateF1AtClose(ctx.ms, t)
			if err != nil {
				return err
			}
			ctx.pending = midSig.TargetWeights
		}
	}
	return nil
}

func stepSingleDate(ctx *bookStepContext, t int) error {
	spec := bookStepSpec{ms: ctx.ms, t: t, pendingWeights: ctx.pending, costBpsRT: 4.0}
	to4, err4, e4 := stepBookBar(&ctx.books.b4, spec)
	if e4 != nil {
		return fmt.Errorf("step 4bp: %w", e4)
	}
	spec.costBpsRT = 10.0
	to10, err10, e10 := stepBookBar(&ctx.books.b10, spec)
	if e10 != nil {
		return fmt.Errorf("step 10bp: %w", e10)
	}
	spec.costBpsRT = 20.0
	to20, err20, e20 := stepBookBar(&ctx.books.b20, spec)
	if e20 != nil {
		return fmt.Errorf("step 20bp: %w", e20)
	}
	ctx.totals.to4 += to4
	ctx.totals.to10 += to10
	ctx.totals.to20 += to20
	ctx.totals.maxErr = math.Max(ctx.totals.maxErr, math.Max(err4, math.Max(err10, err20)))
	ctx.totals.rfEq *= 1.0 + ctx.ms.RfDaily[t]
	if t > 0 {
		ctx.totals.spyEq *= ctx.ms.AdjClose[ctx.spyIdx][t] / ctx.ms.AdjClose[ctx.spyIdx][t-1]
	}
	return nil
}
