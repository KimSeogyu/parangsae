package court

import (
	"errors"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/engine"
	"github.com/KimSeogyu/parangsae/internal/event"
	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func TestReceiptCountsQuarantinedDisclosures(t *testing.T) {
	stream := buildSyntheticEdgeStream(2024)
	last, ok := stream.LastAvailable()
	if !ok {
		t.Fatal("empty synthetic stream")
	}
	var facts []timeline.Fact
	for _, cf := range stream.CausalSlice(timeline.NewDecisionTime(last.Micros())) {
		facts = append(facts, cf.Value())
	}
	filedUs := facts[0].TS.Available.Micros()
	facts = append(facts, timeline.Fact{
		TS:     facts[0].TS,
		Seq:    uint64(len(facts) + 1_000),
		Symbol: "005930",
		Kind:   timeline.FactDisclosure,
		Payload: pit.DisclosureRecord{
			RceptNo: "20240102000001", StockCode: "005930", ReportName: "주요사항보고서(자기주식취득결정)",
			EventTs: timeline.NewEventTs(filedUs), AvailableTs: timeline.NewAvailableTs(filedUs),
			Payload: event.QuarantinedDisclosure{Family: event.FamilyBuyback, RceptNo: "20240102000001", UnreadFields: "shares,amount"},
		},
	})
	withQuarantine, err := timeline.NewStream(facts)
	if err != nil {
		t.Fatal(err)
	}
	receipt := func(s *timeline.Stream) map[string]any {
		v, err := Judge(TrialRequest{
			HypothesisID: "H_QUARANTINE", PreregSHA256: "sha", CumulativeTrialsM: 1, Stream: s,
			StrategyFactory: func() engine.Strategy { return &multiTradeStrat{} }, Config: defaultCourtTestConfig(),
		})
		if err != nil {
			t.Fatal(err)
		}
		return wp6Obj(t, wp6VerdictMap(t, v), "provenance")
	}
	if got := receipt(withQuarantine)["quarantined_disclosures"]; got != float64(1) {
		t.Fatalf("quarantined_disclosures = %v, want 1", got)
	}
	if got, present := receipt(stream)["quarantined_disclosures"]; present {
		t.Fatalf("a stream without quarantined filings must keep its receipt bytes, got %v", got)
	}
}

func TestLiveReceiptGateParsesQuarantineCount(t *testing.T) {
	raw, _ := wp6ProvenReceipt(t)
	counted := wp6MutateReceipt(t, raw, func(prov map[string]any) { prov["quarantined_disclosures"] = 2 })
	if _, err := execution.VerifyProvenReceiptBytes(counted, "multi_trade_event"); err != nil {
		t.Fatalf("receipt with a quarantine count must stay readable: %v", err)
	}
	negative := wp6MutateReceipt(t, raw, func(prov map[string]any) { prov["quarantined_disclosures"] = -1 })
	if _, err := execution.VerifyProvenReceiptBytes(negative, "multi_trade_event"); !errors.Is(err, execution.ErrInvalidReceipt) {
		t.Fatalf("negative quarantine count must be rejected, got %v", err)
	}
}
