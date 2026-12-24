package court

import (
	"fmt"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/engine"
	"github.com/KimSeogyu/parangsae/internal/event"
	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func extractFactDocIDs(f timeline.Fact) []string {
	var ids []string
	addID := func(s string) {
		if t := strings.TrimSpace(s); t != "" {
			ids = append(ids, t)
		}
	}
	switch p := f.Payload.(type) {
	case pit.DisclosureRecord:
		appendDisclosureRecordIDs(p, addID)
	case *pit.DisclosureRecord:
		if p != nil {
			appendDisclosureRecordIDs(*p, addID)
		}
	case event.ParsedDisclosure:
		addID(p.RceptNo)
		addID(p.Supersedes)
	case *event.ParsedDisclosure:
		if p != nil {
			addID(p.RceptNo)
			addID(p.Supersedes)
		}
	case pit.FundamentalRecord:
		addID(p.FilingID)
	case *pit.FundamentalRecord:
		if p != nil {
			addID(p.FilingID)
		}
	}
	return ids
}

func appendDisclosureRecordIDs(p pit.DisclosureRecord, addID func(string)) {
	addID(p.RceptNo)
	addID(p.Supersedes)
	if pd, ok := p.Payload.(event.ParsedDisclosure); ok {
		addID(pd.RceptNo)
		addID(pd.Supersedes)
		return
	}
	if pd, ok := p.Payload.(*event.ParsedDisclosure); ok && pd != nil {
		addID(pd.RceptNo)
		addID(pd.Supersedes)
	}
}

func isDisclosureOrFundamental(f timeline.Fact) bool {
	return f.Kind == timeline.FactDisclosure || f.Kind == timeline.FactFundamental
}

func collectDisclosureRcepts(s *timeline.Stream) map[string]bool {
	if s == nil || s.Len() == 0 {
		return nil
	}
	lastAv, ok := s.LastAvailable()
	if !ok {
		return nil
	}
	out := make(map[string]bool)
	cur := s.Cursor()
	endDT := timeline.NewDecisionTime(lastAv.Micros())
	for {
		cf, ok := cur.NextAt(endDT)
		if !ok {
			break
		}
		f := cf.Value()
		if !isDisclosureOrFundamental(f) {
			continue
		}
		for _, id := range extractFactDocIDs(f) {
			out[id] = true
		}
	}
	return out
}

func firstSeenDocID(f timeline.Fact, seen map[string]bool) string {
	if !isDisclosureOrFundamental(f) {
		return ""
	}
	for _, id := range extractFactDocIDs(f) {
		if seen[id] {
			return id
		}
	}
	return ""
}

func firstOverlappingDisclosureRcept(s *timeline.Stream, seen map[string]bool) string {
	if s == nil || s.Len() == 0 || len(seen) == 0 {
		return ""
	}
	lastAv, ok := s.LastAvailable()
	if !ok {
		return ""
	}
	cur := s.Cursor()
	endDT := timeline.NewDecisionTime(lastAv.Micros())
	for {
		cf, ok := cur.NextAt(endDT)
		if !ok {
			break
		}
		if dup := firstSeenDocID(cf.Value(), seen); dup != "" {
			return dup
		}
	}
	return ""
}

func prevalidateHoldout(req TrialRequest, devStream *timeline.Stream) holdoutPrecheck {
	if fail, hasFail := checkHoldoutRequiredFields(req); hasFail {
		return fail
	}
	lastAv, ok := req.HoldoutStream.LastAvailable()
	if !ok || req.HoldoutStream.Len() == 0 {
		return holdoutPrecheck{
			summary:        "holdout stream empty or contains pre-holdout facts < HoldoutStart 00:00 KST",
			counterexample: "holdout stream has 0 facts",
		}
	}
	if fail, hasFail := checkHoldoutFactDates(req.HoldoutStream, lastAv, req.Config.HoldoutStart); hasFail {
		return fail
	}
	devRcepts := collectDisclosureRcepts(devStream)
	if dup := firstOverlappingDisclosureRcept(req.HoldoutStream, devRcepts); dup != "" {
		return holdoutPrecheck{
			summary:        "holdout stream shares disclosure RceptNo with dev window",
			counterexample: fmt.Sprintf("overlapping rcept_no=%s across dev and holdout", dup),
		}
	}
	return holdoutPrecheck{ok: true}
}

type idleStrategy struct{}

func (idleStrategy) Name() string { return "idle" }

func (idleStrategy) OnDecision(*engine.CausalContext) ([]execution.OrderRequest, error) {
	return nil, nil
}

func checkHoldoutReplay(req TrialRequest, devStream *timeline.Stream) holdoutPrecheck {
	if len(terminalWindowOf(req.HoldoutStream).bars) == 0 {
		return holdoutPrecheck{
			summary:        "holdout window is empty",
			counterexample: fmt.Sprintf("no bar, trade or quote from %s on", req.Config.HoldoutStart.ISO()),
		}
	}
	if markets := checkHoldoutMarkets(req, devStream); !markets.ok {
		return markets
	}
	if !anyOrderCanFill(req.HoldoutStream, req.Config) {
		return holdoutPrecheck{
			summary: "no order can fill in the holdout stream",
			counterexample: fmt.Sprintf("no symbol priced in %s has a verified bar or a book %d bars or more after the first decision, which the +1 bar delay run needs",
				ledger.MarketCurrency(req.Config.Costs.Market), req.Config.FillDelayBars+1),
		}
	}
	if err := CheckSharedSymbol(req); err != nil {
		return holdoutPrecheck{summary: "holdout stream shares no tradable symbol with dev", counterexample: err.Error()}
	}
	if _, fail := runHoldoutBase(req, holdoutRefOf(req), idleStrategy{}); fail != nil {
		return holdoutPrecheck{summary: "holdout stream cannot be replayed", counterexample: fail.counterexample}
	}
	return holdoutPrecheck{ok: true}
}

func checkHoldoutRequiredFields(req TrialRequest) (holdoutPrecheck, bool) {
	if req.Config.HoldoutStart.IsZero() {
		return holdoutPrecheck{
			summary:        "HoldoutStart date required",
			counterexample: "HoldoutStart is zero",
		}, true
	}
	if strings.TrimSpace(req.PreregSHA256) == "" {
		return holdoutPrecheck{
			summary:        "missing preregistration sha256",
			counterexample: "prereg_sha256 is empty",
		}, true
	}
	if strings.TrimSpace(req.HypothesisID) == "" {
		return holdoutPrecheck{
			summary:        "missing hypothesis id",
			counterexample: "hypothesis_id is empty",
		}, true
	}
	if req.HoldoutStream == nil {
		return holdoutPrecheck{
			summary:        "missing holdout stream",
			counterexample: "holdout_stream is nil",
		}, true
	}
	return holdoutPrecheck{}, false
}

func checkHoldoutFactDates(s *timeline.Stream, lastAv timeline.AvailableTs, start timeline.Date) (holdoutPrecheck, bool) {
	cur := s.Cursor()
	endDT := timeline.NewDecisionTime(lastAv.Micros())
	for {
		cf, hasNext := cur.NextAt(endDT)
		if !hasNext {
			break
		}
		if valid, reason := engine.IsValidHoldoutFact(cf.Value(), start); !valid {
			return holdoutPrecheck{
				summary:        "holdout stream empty or contains pre-holdout facts < HoldoutStart 00:00 KST",
				counterexample: reason,
			}, true
		}
	}
	return holdoutPrecheck{}, false
}
