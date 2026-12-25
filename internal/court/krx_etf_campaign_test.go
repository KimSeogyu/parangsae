package court

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type campaignStreamRecord struct {
	Kind        string        `json:"kind"`
	Date        timeline.Date `json:"date"`
	EventTs     int64         `json:"event_ts"`
	AvailableTs int64         `json:"available_ts"`
	ReceivedTs  int64         `json:"received_ts"`
	Symbol      string        `json:"symbol"`
	Bar         *struct {
		RawOpen     string `json:"raw_open"`
		RawHigh     string `json:"raw_high"`
		RawLow      string `json:"raw_low"`
		RawClose    string `json:"raw_close"`
		PrevClose   string `json:"prev_close"`
		Volume      string `json:"volume"`
		IsHalted    bool   `json:"is_halted"`
		IsDelisted  bool   `json:"is_delisted"`
		VerifiedRaw bool   `json:"verified_raw"`
	} `json:"bar"`
	CorpAction *struct {
		ActionKind   string `json:"action_kind"`
		CashPerShare string `json:"cash_per_share"`
	} `json:"corp_action"`
}

func loadCampaignETFDataset(t *testing.T, path string) (*testSplitFactFactory, spec.InstrumentID) {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()

	interner := spec.NewMutableInternerFrom(nil)
	var facts []timeline.Fact
	var keys []uint32
	seenKeys := make(map[uint32]bool)
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	seq := uint64(0)
	for sc.Scan() {
		line := sc.Bytes()
		if len(line) == 0 {
			continue
		}
		var rec campaignStreamRecord
		if err := json.Unmarshal(line, &rec); err != nil {
			t.Fatalf("unmarshal line %d: %v", seq+1, err)
		}
		seq++
		id := spec.InstrumentID{VenueID: spec.VenueIDKRX, MarketType: spec.MarketETF, NativeSymbol: rec.Symbol}
		k := interner.Intern(id, spec.BoardETF)
		if !seenKeys[k] {
			seenKeys[k] = true
			keys = append(keys, k)
		}
		ts := timeline.Timestamps{SourceEvent: rec.EventTs, SourceAvailable: rec.AvailableTs, LocalReceived: rec.ReceivedTs, IngestSeq: seq}
		switch rec.Kind {
		case "bar":
			o, _ := fixed.ParseInt128(rec.Bar.RawOpen)
			h, _ := fixed.ParseInt128(rec.Bar.RawHigh)
			l, _ := fixed.ParseInt128(rec.Bar.RawLow)
			c, _ := fixed.ParseInt128(rec.Bar.RawClose)
			pc, _ := fixed.ParseInt128(rec.Bar.PrevClose)
			vol, _ := fixed.ParseInt128(rec.Bar.Volume)
			var flags uint16
			if rec.Bar.VerifiedRaw {
				flags |= timeline.FactFlagBarVerifiedRaw
			}
			if rec.Bar.IsHalted {
				flags |= timeline.FactFlagBarHalted
			}
			if rec.Bar.IsDelisted {
				flags |= timeline.FactFlagBarDelisted
			}
			facts = append(facts, timeline.NewBarFact(ts, k, timeline.BarPayload{
				Date: rec.Date, Open: o, High: h, Low: l, Close: c, PrevClose: pc, Volume: vol, Flags: flags,
			}))
		case "corp_action":
			cps, _ := fixed.ParseInt128(rec.CorpAction.CashPerShare)
			facts = append(facts, timeline.NewCorpActionFact(ts, k, timeline.CorpActionPayload{
				Kind: timeline.CorpActionCashDividend, CashPerShare: cps,
			}))
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	fac := newTestSplitFactFactory()
	fac.addDataset("campaign.manifest.json", facts, forward.ManifestMeta{
		Split: "dev", AssetClass: spec.AssetKRXEquity, BarInterval: "1d",
		Interner: interner, TradableInstrumentKeys: keys,
	})
	return fac, spec.InstrumentID{VenueID: spec.VenueIDKRX, MarketType: spec.MarketETF, NativeSymbol: "069500"}
}

func TestKRXETFCampaignReconciliation(t *testing.T) {
	streamPath := filepath.Join(courtRepoRoot, "data", "campaign_20261222", "etf_multi_2013_2024.jsonl")
	if _, err := os.Stat(streamPath); errors.Is(err, os.ErrNotExist) {
		t.Skipf("skipping KRX ETF campaign reconciliation: %s absent", streamPath)
	}
	fac, benchID := loadCampaignETFDataset(t, streamPath)
	req := defaultCourtTestRequest(t, fac, "campaign.manifest.json")
	req.Track = TrackBetaAudit
	req.LiquidityPolicy = spec.LiquidityETFLP
	req.BenchmarkID = benchID
	req.InitialCapital = map[spec.Realm]map[spec.AssetID]fixed.Int128{krxTestRealm(): {spec.AssetKRW: mustInt128(100_000_000)}}
	req.StrategyFactory = func() runtime.Strategy {
		bought := false
		return &funcTestStrat{
			name: "campaign_etf_hold",
			fn: func(availUs int64, view runtime.PortfolioView) ([]runtime.Intent, error) {
				if bought {
					return nil, nil
				}
				bought = true
				return []runtime.Intent{{
					IntentID: "buy-" + strconv.FormatInt(availUs, 10), Action: runtime.IntentSubmit,
					Realm: view.DefaultRealm(), InstrumentID: benchID, Side: spec.SideBuy, OrderType: spec.OrderMarket, TIF: spec.TIFMOC, Qty: mustInt128(1000),
				}}, nil
			},
		}
	}
	v, err := Judge(context.Background(), req)
	if err != nil {
		t.Fatalf("Judge failed: %v", err)
	}
	if v.Status != StatusAuditPass {
		t.Fatalf("expected StatusAuditPass:\n%s", FormatVerdict(v))
	}
}
