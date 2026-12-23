package court

import (
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/engine"
	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type w2RightsCase struct {
	sessions    int
	grantIdx    int
	subKRW      int64
	lastUnderly int
	exerciseIdx int
	sellIdx     int
	regrantIdx  int
}

func w2RightsActionFact(seq uint64, d timeline.Date, kind ledger.CorpActionKind, subKRW int64) timeline.Fact {
	sub, err := fixed.PriceFromInt(subKRW)
	if err != nil {
		panic(err)
	}
	open := d.KSTMarketOpenMicros()
	return timeline.Fact{
		TS:     timeline.Timestamps{Event: timeline.NewEventTs(open), Available: timeline.NewAvailableTs(open)},
		Seq:    seq,
		Symbol: "UND001",
		Kind:   timeline.FactCorpAction,
		Payload: ledger.CorpAction{
			Date: d, Symbol: "UND001", Kind: kind, Num: 1, Den: 2, CashPerShare: sub, EntitlementSymbol: "UND001.RT",
		},
	}
}

func w2JudgeHeldRights(t *testing.T, c w2RightsCase) Proposition {
	t.Helper()
	days := wp6KRXSessions(timeline.MakeDate(2024, time.January, 2), c.sessions)
	var facts []timeline.Fact
	add := func(f timeline.Fact) {
		f.Seq = uint64(len(facts) + 1)
		facts = append(facts, f)
	}
	for i, d := range days {
		if i == c.grantIdx {
			add(w2RightsActionFact(0, d, ledger.CorpRightsEntitlement, c.subKRW))
		}
		if c.exerciseIdx > 0 && i == c.exerciseIdx {
			add(w2RightsActionFact(0, d, ledger.CorpRightsExercise, c.subKRW))
			add(w2RightsActionFact(0, d, ledger.CorpRightsEntitlement, c.subKRW))
		}
		if c.regrantIdx > 0 && i == c.regrantIdx {
			add(w2RightsActionFact(0, d, ledger.CorpRightsEntitlement, c.subKRW))
		}
		if i <= c.lastUnderly {
			add(mkCourtBarFact(0, d, "UND001", 10_000, 0, true))
		}
		add(mkCourtBarFact(0, d, "LIVE02", 10_000, 0, true))
	}
	s, err := timeline.NewStream(facts)
	if err != nil {
		t.Fatal(err)
	}
	strat := &funcTestStrat{name: "hold_rights", fn: func(ctx *engine.CausalContext) ([]execution.OrderRequest, error) {
		side, id := ledger.SideBuy, "rights-buy"
		switch {
		case c.sellIdx > 0 && ctx.Date() == days[c.sellIdx]:
			side, id = ledger.SideSell, "rights-sell-underlying"
		case ctx.Date() != days[1]:
			return nil, nil
		}
		q, _ := fixed.QtyFromInt(10)
		return []execution.OrderRequest{{
			ClientOrderID: id, Symbol: "UND001", Market: instrument.MarketKRXKOSPI,
			Side: side, Type: execution.OrderMarket, Qty: q,
		}}, nil
	}}
	res, err := engine.Run(s, strat, defaultCourtTestConfig())
	if err != nil {
		t.Fatal(err)
	}
	if pos := res.FinalLedger.Positions["UND001.RT"]; pos == nil || pos.Qty.IsZero() {
		t.Fatalf("setup: the run must end holding UND001.RT")
	}
	if core := judgeAccountingAndFills(res); !core.Passed {
		t.Fatalf("setup: verified marks and conservation must hold: %+v", core)
	}
	return judgeRealFillsAndFreshMarks(res, terminalWindowOf(s))
}

func TestW2P2AcceptsRecentRightsMarkedFromFreshUnderlying(t *testing.T) {
	limit := engine.MaxMissingBarSessions
	for name, c := range map[string]w2RightsCase{
		"granted_on_last_session":     {sessions: 12, grantIdx: 11, subKRW: 8_000, lastUnderly: 11},
		"granted_two_sessions_ago":    {sessions: 12, grantIdx: 9, subKRW: 8_000, lastUnderly: 11},
		"granted_at_the_limit":        {sessions: 12, grantIdx: 11 - limit, subKRW: 8_000, lastUnderly: 11},
		"zero_intrinsic_value":        {sessions: 12, grantIdx: 9, subKRW: 12_000, lastUnderly: 11},
		"underlying_bar_at_the_limit": {sessions: 14, grantIdx: 9, subKRW: 8_000, lastUnderly: 13 - limit},
		"earlier_offering_not_held":   {sessions: 20, grantIdx: 1, subKRW: 8_000, lastUnderly: 19, regrantIdx: 19},
		"regranted_after_exercise":    {sessions: 20, grantIdx: 4, subKRW: 8_000, lastUnderly: 19, exerciseIdx: 17},
	} {
		if p2 := w2JudgeHeldRights(t, c); !p2.Passed {
			t.Errorf("%s: a recent right valued from its fresh underlying is not a stale mark: summary=%q counterexample=%q", name, p2.Summary, p2.Counterexample)
		}
	}
}

func TestW2P2RefutesRightsWithoutExpiryOrFreshUnderlying(t *testing.T) {
	limit := engine.MaxMissingBarSessions
	for name, c := range map[string]struct {
		rights         w2RightsCase
		summary, about string
	}{
		"held_past_the_limit": {
			rights:  w2RightsCase{sessions: 12, grantIdx: 10 - limit, subKRW: 8_000, lastUnderly: 11},
			summary: "without an expiry or exercise record", about: "granted=",
		},
		"older_grant_still_held": {
			rights:  w2RightsCase{sessions: 20, grantIdx: 4, subKRW: 8_000, lastUnderly: 19, regrantIdx: 19},
			summary: "without an expiry or exercise record", about: "granted=",
		},
		"underlying_bars_stopped": {
			rights:  w2RightsCase{sessions: 14, grantIdx: 4, subKRW: 8_000, lastUnderly: 12 - limit, sellIdx: 5},
			summary: "stale terminal mark", about: "symbol=UND001.RT underlying=UND001 last_bar=",
		},
	} {
		p2 := w2JudgeHeldRights(t, c.rights)
		if p2.Passed || !strings.Contains(p2.Summary, c.summary) || !strings.Contains(p2.Counterexample, c.about) {
			t.Errorf("%s: P2 must refute naming %q and %q, got passed=%v summary=%q counterexample=%q", name, c.summary, c.about, p2.Passed, p2.Summary, p2.Counterexample)
		}
	}
}
