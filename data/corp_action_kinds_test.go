package data

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func everyCorpActionKind(t *testing.T) map[string]timeline.Fact {
	t.Helper()
	day := timeline.MakeDate(2024, time.March, 5)
	at := timeline.Timestamps{
		Event:     timeline.NewEventTs(day.KSTMarketOpenMicros()),
		Available: timeline.NewAvailableTs(day.KSTMarketOpenMicros()),
		Received:  timeline.NewReceivedTs(day.KSTMarketOpenMicros()),
	}
	cash, err := fixed.PriceFromInt(1_000)
	if err != nil {
		t.Fatal(err)
	}
	facts := make(map[string]timeline.Fact)
	for name, act := range map[string]ledger.CorpAction{
		"SPLIT":              {Kind: ledger.CorpSplit, Num: 4, Den: 1, CashPerShare: cash},
		"CASH_DIVIDEND":      {Kind: ledger.CorpCashDividend, CashPerShare: cash},
		"RIGHTS_ENTITLEMENT": {Kind: ledger.CorpRightsEntitlement, Num: 1, Den: 2, CashPerShare: cash, EntitlementSymbol: "005930.RT"},
		"RIGHTS_EXERCISE":    {Kind: ledger.CorpRightsExercise, Num: 1, Den: 1, CashPerShare: cash, EntitlementSymbol: "005930.RT"},
		"DELIST":             {Kind: ledger.CorpDelist, CashPerShare: cash},
		"TENDER_PRO_RATA":    {Kind: ledger.CorpTenderProRata, Num: 1, Den: 2, CashPerShare: cash, TaxBps: fixed.NewBps(20)},
		"APPRAISAL_LOCK":     {Kind: ledger.CorpAppraisalLock, Num: 1, Den: 2},
		"APPRAISAL_SETTLE":   {Kind: ledger.CorpAppraisalSettle, Num: 1, Den: 2, CashPerShare: cash, TaxBps: fixed.NewBps(20)},
		"SPIN_OFF":           {Kind: ledger.CorpSpinOff, Num: 1, Den: 5, EntitlementSymbol: "000660"},
	} {
		act.Date, act.Symbol, act.Market = day, "005930", instrument.MarketKRXKOSPI
		facts[name] = timeline.Fact{TS: at, Seq: 1, Symbol: act.Symbol, Kind: timeline.FactCorpAction, Payload: act}
	}
	return facts
}

func TestWriteStreamJSONLWritesEveryCorpActionKind(t *testing.T) {
	t.Parallel()
	for name, fact := range everyCorpActionKind(t) {
		stream, err := timeline.NewStream([]timeline.Fact{fact})
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(t.TempDir(), "stream.jsonl")
		if err := WriteStreamJSONL(path, stream); err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(raw), `"action_kind":"`+name+`"`) {
			t.Errorf("%s was written as %s", name, raw)
		}
	}
}
