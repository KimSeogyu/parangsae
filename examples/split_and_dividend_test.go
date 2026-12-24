package examples_test

import (
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/KimSeogyu/parangsae/court"
	"github.com/KimSeogyu/parangsae/data"
	"github.com/KimSeogyu/parangsae/engine"
	"github.com/KimSeogyu/parangsae/fixed"
	"github.com/KimSeogyu/parangsae/instrument"
	"github.com/KimSeogyu/parangsae/strategy"
)

type holdThousand struct {
	ordered bool
	shares  float64
}

func (*holdThousand) Name() string { return "hold_thousand" }

func (s *holdThousand) OnBar(ctx *strategy.Context) ([]strategy.Order, error) {
	s.shares = ctx.PositionQty("DEMO")
	if s.ordered {
		return nil, nil
	}
	s.ordered = true
	order, err := strategy.MarketBuy("DEMO", 1000)
	return []strategy.Order{order}, err
}

func isCorpAction(line string) bool { return strings.Contains(line, `"kind":"corp_action"`) }

func documentedCorpActions(t *testing.T) []string {
	t.Helper()
	block := regexp.MustCompile("(?s)```json\n(.*?)```").FindStringSubmatch(readDoc(t, "docs/quickstart.md"))
	if block == nil {
		t.Fatal("docs/quickstart.md has no JSON sample")
	}
	return slices.Collect(strings.Lines(block[1]))
}

func TestDocumentedSplitAndDividendLinesPreventAFalseLoss(t *testing.T) {
	doc := readDoc(t, "docs/quickstart.md")
	bars := slices.DeleteFunc(slices.Collect(strings.Lines(readDoc(t, "examples/split_and_dividend/sample.jsonl"))), isCorpAction)
	actions := documentedCorpActions(t)
	if len(actions) != 2 || !isCorpAction(actions[0]) || !isCorpAction(actions[1]) {
		t.Fatalf("the documented sample is %q, want one split and one dividend", actions)
	}
	for name, tc := range map[string]struct {
		lines      []string
		wantShares float64
		wantProfit string
		documented string
	}{
		"documented lines after the bars": {slices.Concat(bars, actions), 4000, "23699.975", "a profit of 23,699.975"},
		"split only":                      {slices.Concat(actions[:1], bars), 4000, "19699.975", ""},
		"neither":                         {bars, 1000, "-370300.025", "a loss of 370,300.025"},
	} {
		stream, err := data.LoadStreamJSONL(strings.NewReader(strings.Join(tc.lines, "")))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		holder := &holdThousand{}
		cfg := engine.DefaultConfig(instrument.MarketUS)
		res, err := engine.Run(stream, holder, cfg)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		trades := res.TradePnLs()
		if len(trades) != 1 || holder.shares != tc.wantShares {
			t.Fatalf("%s: %d trades and %v shares, want one trade and %v shares", name, len(trades), holder.shares, tc.wantShares)
		}
		if profit := fixed.FormatDecimal(trades[0].NetPnL.Ticks()); profit != tc.wantProfit || !strings.Contains(doc, tc.documented) {
			t.Errorf("%s: profit %s, want %s, which docs/quickstart.md states as %q", name, profit, tc.wantProfit, tc.documented)
		}
		verdict, err := court.Judge(court.Request{
			HypothesisID: "split_and_dividend", Stream: stream, Config: cfg, Track: court.TrackBetaAudit,
			StrategyFactory: func() strategy.Strategy { return &holdThousand{} },
		})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		equity, err := res.FinalEquity()
		if err != nil || verdict.Status != court.StatusAuditPass || verdict.FinalEquityTicks != equity.Ticks() {
			t.Errorf("%s: the court gave %s with %d ticks, want AUDIT_PASS with the %d ticks of the run (%v)", name, verdict.Status, verdict.FinalEquityTicks, equity.Ticks(), err)
		}
	}
}
