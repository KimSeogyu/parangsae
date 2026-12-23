// Package report renders offline single-file HTML tearsheets and multi-strategy comparison reports.
package report

import (
	"bytes"
	"errors"
	"fmt"
	"strings"

	"github.com/KimSeogyu/parangsae/court"
	"github.com/KimSeogyu/parangsae/engine"
	"github.com/KimSeogyu/parangsae/fixed"
	intengine "github.com/KimSeogyu/parangsae/internal/engine"
	intforward "github.com/KimSeogyu/parangsae/internal/forward"
	intpit "github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/timeline"
)

// ErrInvalidReportInput indicates missing or invalid tearsheet or comparison inputs.
var ErrInvalidReportInput = errors.New("report: invalid input")

// TearsheetInput supplies a court verdict and optional engine result and benchmark curve.
type TearsheetInput struct {
	// Verdict holds the epistemic court or beta audit judgement.
	Verdict court.Verdict

	// Result holds the completed backtest run used for equity, drawdown, and attribution charts.
	Result *engine.Result

	// Benchmark optionally supplies an equity/price curve for benchmark comparison overlay.
	Benchmark []engine.EquityPoint
}

// RenderHTML renders a standalone single-file offline HTML tearsheet for in.
func RenderHTML(in TearsheetInput) ([]byte, error) {
	var raw *intengine.RunResult
	if in.Result != nil {
		raw = in.Result.InternalResult()
	}
	return RenderInternalHTML(in.Verdict, raw, in.Benchmark)
}

// WriteHTMLFile atomically writes RenderHTML(in) to path.
func WriteHTMLFile(path string, in TearsheetInput) error {
	if strings.TrimSpace(path) == "" {
		return fmt.Errorf("%w: empty output path", ErrInvalidReportInput)
	}
	b, err := RenderHTML(in)
	if err != nil {
		return err
	}
	return intforward.WriteFileAtomic(path, b, 0o600)
}

// RenderInternalHTML renders a standalone HTML tearsheet from a verdict and internal RunResult.
func RenderInternalHTML(verdict court.Verdict, res *intengine.RunResult, benchmark []engine.EquityPoint) ([]byte, error) {
	vm := buildTearsheetView(verdict, res, benchmark)
	var buf bytes.Buffer
	if err := tearsheetTmpl.Execute(&buf, vm); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// WriteInternalHTMLFile atomically writes RenderInternalHTML to path.
func WriteInternalHTMLFile(path string, verdict court.Verdict, res *intengine.RunResult, benchmark []engine.EquityPoint) error {
	if strings.TrimSpace(path) == "" {
		return fmt.Errorf("%w: empty output path", ErrInvalidReportInput)
	}
	b, err := RenderInternalHTML(verdict, res, benchmark)
	if err != nil {
		return err
	}
	return intforward.WriteFileAtomic(path, b, 0o600)
}

// ExtractBenchmarkCurve extracts session-close EquityPoint values for symbol from stream.
func ExtractBenchmarkCurve(stream *timeline.Stream, symbol string) []engine.EquityPoint {
	sym := strings.TrimSpace(symbol)
	if stream == nil || sym == "" || stream.Len() == 0 {
		return nil
	}
	lastAv, ok := stream.LastAvailable()
	if !ok {
		return nil
	}
	var out []engine.EquityPoint
	cur := stream.Cursor()
	endDT := timeline.NewDecisionTime(lastAv.Micros())
	for {
		cf, hasNext := cur.NextAt(endDT)
		if !hasNext {
			break
		}
		f := cf.Value()
		if f.Kind != timeline.FactBar {
			continue
		}
		bar, ok := marketBarFromPayload(f.Payload)
		if !ok || bar.Symbol != sym || bar.IsDelisted || bar.RawClose.Ticks() <= 0 {
			continue
		}
		pt := engine.EquityPoint{
			Date:         bar.Date,
			DecisionTime: timeline.NewDecisionTime(f.TS.Available.Micros()),
			Equity:       fixed.NewCash(bar.RawClose.Ticks()),
		}
		if n := len(out); n > 0 && out[n-1].Date == pt.Date {
			out[n-1] = pt
			continue
		}
		out = append(out, pt)
	}
	return out
}

func marketBarFromPayload(payload any) (intpit.MarketBar, bool) {
	switch b := payload.(type) {
	case intpit.MarketBar:
		return b, true
	case *intpit.MarketBar:
		if b != nil {
			return *b, true
		}
	}
	return intpit.MarketBar{}, false
}
