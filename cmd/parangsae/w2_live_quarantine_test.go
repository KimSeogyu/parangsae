package main

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/engine"
	"github.com/KimSeogyu/parangsae/internal/event/rights"
	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/ingest/opendart"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func TestW2LiveSkipsAFilingThatTheCourtQuarantines(t *testing.T) {
	t.Parallel()
	exRights := timeline.MakeDate(2026, time.December, 21)
	filed := instrument.AddKRXTradingDays(exRights, -10)
	const sym = "247540"
	readable := wp8bRightsXML(exRights)
	for _, tc := range []struct {
		name, xml, unread string
		entries           int
	}{
		{"readable", readable, "", 1},
		{"sizes_in_an_attachment", strings.NewReplacer("보통주식 1,000,000주", "별첨 참조", "8,000원", "별첨 참조").Replace(readable), "new_shares,issue_price", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v, f := wp8bSetupLive(t, 50_000_000)
			f.windows = wp8bProductionSessionWindows
			v.setSpot(sym, 50_000)
			item := v.addFiling(t, wp8bFiling{sym: sym, corpCode: "01133217", corpName: "에코프로비엠", filed: filed, seq: 10, reportNm: "주요사항보고서(유상증자결정)", xml: tc.xml})
			v.setDartByRange([]opendart.ListItem{item})
			c := newWP8bStrategyRunner(t, v, f, "kr_rights_exrights_v1", rights.Parser{}, []string{"B001"})
			var logs bytes.Buffer
			c.runner.logger = slog.New(slog.NewTextHandler(&logs, nil))
			if err := c.poll(wp8bKST(exRights, 9, 0, 30)); err != nil {
				t.Fatalf("ex-rights session poll: %v", err)
			}

			var facts []timeline.Fact
			seq := uint64(1)
			for d := filed; !d.After(instrument.AddKRXTradingDays(exRights, 7)); d = instrument.AddKRXTradingDays(d, 1) {
				facts = append(facts, mkCLIBarFact(seq, d, sym, instrument.MarketKRXKOSPI, 50_000, 50_000, 50_000, 50_000, 50_000))
				seq++
			}
			facts = append(facts, wp8bCourtDisclosureFact(t, seq, item, v.zipBytes(item.RceptNo), rights.Parser{}, ""))
			stream, err := timeline.NewStream(facts)
			if err != nil {
				t.Fatal(err)
			}
			cash, _ := fixed.CashFromInt(50_000_000)
			res, err := engine.Run(stream, &rightsExchangeStrat{}, engine.RunConfig{Mode: execution.ModeBacktest, InitialCash: cash, Costs: instrument.DefaultKRXSchedule(instrument.MarketKRXKOSPI), FillDelayBars: 1})
			if err != nil {
				t.Fatal(err)
			}
			if court, live := len(res.Fills) > 0, len(v.buyPosts()); court != (tc.entries > 0) || live != tc.entries {
				t.Fatalf("court traded=%v, live entries=%d, want %d in both", court, live, tc.entries)
			}
			if tc.unread == "" {
				return
			}
			if out := logs.String(); !strings.Contains(out, "quarantined") || !strings.Contains(out, item.RceptNo) || !strings.Contains(out, tc.unread) {
				t.Fatalf("live must name the quarantined filing and its unread fields\n%s", out)
			}
			if got := c.runner.state.filings[item.RceptNo].status; got != liveFilingDone {
				t.Fatalf("a quarantined filing must not be evaluated again, status %q", got)
			}
		})
	}
}
