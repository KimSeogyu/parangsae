package parangsae

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type facadePortfolioView struct {
	rv      runtime.PortfolioView
	reg     *spec.Registry
	availUs int64
}

func (v facadePortfolioView) DefaultRealm() Realm { return fromSpecRealm(v.rv.DefaultRealm()) }

func (v facadePortfolioView) Realms() []Realm {
	src := v.rv.Realms()
	out := make([]Realm, len(src))
	for i, r := range src {
		out[i] = fromSpecRealm(r)
	}
	return out
}

func (v facadePortfolioView) RealmForInstrument(id InstrumentID) (Realm, bool) {
	r, ok := v.rv.RealmForInstrument(toSpecID(id))
	return fromSpecRealm(r), ok
}

func (v facadePortfolioView) Cash(realm Realm, asset string) string {
	sr, err := toSpecRealm(realm)
	if err != nil {
		return "0"
	}
	return v.rv.Cash(sr, spec.AssetID(asset)).String()
}

func (v facadePortfolioView) FreeMargin(realm Realm, asset string) (string, error) {
	sr, err := toSpecRealm(realm)
	if err != nil {
		return "", err
	}
	m, err := v.rv.FreeMargin(sr, spec.AssetID(asset))
	return m.String(), err
}

func (v facadePortfolioView) PositionQty(realm Realm, id InstrumentID) string {
	sr, err := toSpecRealm(realm)
	if err != nil {
		return "0"
	}
	return v.rv.Position(sr, toSpecID(id)).NetQty.String()
}

func (v facadePortfolioView) HeldInstruments(realm Realm) []InstrumentID {
	sr, err := toSpecRealm(realm)
	if err != nil {
		return nil
	}
	src := v.rv.HeldInstruments(sr)
	out := make([]InstrumentID, len(src))
	for i, id := range src {
		out[i] = fromSpecID(id)
	}
	return out
}

func (v facadePortfolioView) MarkPrice(id InstrumentID) (string, bool) {
	px, _, ok := v.rv.MarkPrice(toSpecID(id))
	if !ok {
		return "", false
	}
	return px.String(), true
}

func (v facadePortfolioView) WorkingOrders(realm Realm, id InstrumentID) []string {
	sr, err := toSpecRealm(realm)
	if err != nil {
		return nil
	}
	wos := v.rv.WorkingOrders(sr, toSpecID(id))
	out := make([]string, len(wos))
	for i, wo := range wos {
		out[i] = wo.ClientOrderID
	}
	return out
}

func (v facadePortfolioView) Equity(realm Realm, quoteAsset string) (string, error) {
	sr, err := toSpecRealm(realm)
	if err != nil {
		return "", err
	}
	eq, err := v.rv.Equity(sr, spec.AssetID(quoteAsset))
	return eq.String(), err
}

func (v facadePortfolioView) rebalanceMeta(id InstrumentID) (rebalanceInstrumentMeta, bool) {
	sid := toSpecID(id)
	board, _ := v.rv.BoardFor(sid)
	listing, err := v.reg.ListingAt(sid, board, v.availUs)
	if err != nil {
		return rebalanceInstrumentMeta{}, false
	}
	res := fixed.MustBps(min(fixed.BpsDenom, listing.TakerFeeBps.Int64()+listing.SlippageBps.Int64()))
	return rebalanceInstrumentMeta{listing.LotStep, res, defaultVenueTIF(v.reg, sid.VenueID)}, true
}

func defaultVenueTIF(reg *spec.Registry, venueID spec.VenueID) string {
	v, err := reg.Venue(venueID)
	if err == nil && slices.Contains(v.AllowedTIFs, spec.TIFDay) {
		return string(spec.TIFDay)
	}
	return string(spec.TIFIOC)
}

type facadeStrategyAdapter struct {
	s   Strategy
	reg *spec.Registry
}

func adaptStrategy(s Strategy, reg *spec.Registry) runtime.Strategy {
	return &facadeStrategyAdapter{s: s, reg: reg}
}

func (a *facadeStrategyAdapter) OnFact(ev timeline.Causal[timeline.Fact], view runtime.PortfolioView) error {
	id, _ := view.InstrumentByKey(ev.Value().InstrumentKey)
	f := Fact{id: fromSpecID(id), raw: ev.Value()}
	if f.Kind() == "" {
		return nil
	}
	return a.s.OnFact(&facadeCausalFact{raw: ev, fact: f, in: view}, facadePortfolioView{view, a.reg, ev.AvailableTs()})
}

func (a *facadeStrategyAdapter) OnWarmupFact(ev timeline.Causal[timeline.Fact], view runtime.PortfolioView) error {
	return a.OnFact(ev, view)
}

func (a *facadeStrategyAdapter) OnDecision(availUs int64, view runtime.PortfolioView) ([]runtime.Intent, error) {
	raw, err := a.s.OnDecision(availUs, facadePortfolioView{view, a.reg, availUs})
	if err != nil || len(raw) == 0 {
		return nil, err
	}
	out := make([]runtime.Intent, len(raw))
	for i, in := range raw {
		converted, err := convertFacadeIntent(in, a.reg)
		if err != nil {
			return nil, err
		}
		out[i] = converted
	}
	return out, nil
}

func (*facadeStrategyAdapter) Ready() bool               { return true }
func (a *facadeStrategyAdapter) CanonicalSpec() string   { return a.s.CanonicalSpec() }
func (*facadeStrategyAdapter) Snapshot() ([]byte, error) { return nil, nil }
func (*facadeStrategyAdapter) Restore([]byte) error      { return nil }

func convertFacadeIntent(in Intent, reg *spec.Registry) (runtime.Intent, error) {
	sr, err := toSpecRealm(in.Realm)
	if err != nil {
		return runtime.Intent{}, err
	}
	if in.Action == "cancel" {
		if strings.TrimSpace(in.TargetClientOrderID) == "" {
			return runtime.Intent{}, errors.New("parangsae: cancel intent requires TargetClientOrderID")
		}
		return runtime.Intent{Action: runtime.IntentCancel, TargetClientOrderID: in.TargetClientOrderID, Realm: sr}, nil
	}
	if in.Action != "" && in.Action != "submit" {
		return runtime.Intent{}, fmt.Errorf("parangsae: invalid intent action %q", in.Action)
	}
	return convertSubmitIntent(in, sr, reg)
}

func convertSubmitIntent(in Intent, sr spec.Realm, reg *spec.Registry) (runtime.Intent, error) {
	sid := toSpecID(in.InstrumentID)
	qty, err := parseDec(in.Qty, true)
	if err != nil || sid.Validate() != nil {
		return runtime.Intent{}, errors.New("parangsae: invalid submit intent instrument or qty")
	}
	tif := spec.TimeInForce(in.TIF)
	if spec.OrderType(in.OrderType) == spec.OrderMarket && tif == "" {
		tif = spec.TimeInForce(defaultVenueTIF(reg, sid.VenueID))
	}
	var limPx, stopPx fixed.Int128
	if strings.TrimSpace(in.LimitPrice) != "" {
		if limPx, err = parseDec(in.LimitPrice, true); err != nil {
			return runtime.Intent{}, err
		}
	}
	if strings.TrimSpace(in.StopPrice) != "" {
		if stopPx, err = parseDec(in.StopPrice, true); err != nil {
			return runtime.Intent{}, err
		}
	}
	return runtime.Intent{
		Action: runtime.IntentSubmit, Realm: sr, InstrumentID: sid, Side: spec.Side(in.Side),
		OrderType: spec.OrderType(in.OrderType), TIF: tif, Qty: qty, LimitPrice: limPx,
		StopPrice: stopPx, ReduceOnly: in.ReduceOnly, LocateID: in.LocateID,
	}, nil
}

func toSpecID(id InstrumentID) spec.InstrumentID {
	return spec.InstrumentID{VenueID: spec.VenueID(id.VenueID), MarketType: spec.MarketType(id.MarketType), NativeSymbol: id.NativeSymbol}
}
func fromSpecID(id spec.InstrumentID) InstrumentID {
	return InstrumentID{string(id.VenueID), string(id.MarketType), id.NativeSymbol}
}
func toSpecRealm(r Realm) (spec.Realm, error) {
	sr := spec.Realm{Env: spec.Env(r.Env), VenueID: spec.VenueID(r.VenueID), AccountID: r.AccountID}
	return sr, sr.Validate()
}
func fromSpecRealm(r spec.Realm) Realm {
	return Realm{string(r.Env), string(r.VenueID), r.AccountID}
}
func loadRegistry(specDir string) (*spec.Registry, error) {
	if strings.TrimSpace(specDir) == "" {
		sub, err := EmbeddedMarketsFS()
		if err != nil {
			return nil, err
		}
		return spec.LoadRegistryFS(sub)
	}
	return spec.LoadRegistry(specDir)
}

func resolveReportingCurrency(raw string, reg *spec.Registry, defRealm spec.Realm) (spec.AssetID, error) {
	if strings.TrimSpace(raw) != "" {
		return spec.AssetID(strings.TrimSpace(raw)), nil
	}
	v, err := reg.Venue(defRealm.VenueID)
	if err != nil {
		return "", err
	}
	return v.AccountBaseCurrency, nil
}

func resolveBacktestLiquidity(raw string, meta forward.ManifestMeta) spec.LiquidityPolicy {
	if raw == string(spec.LiquidityVolumeCap) || raw == string(spec.LiquidityETFLP) {
		return spec.LiquidityPolicy(raw)
	}
	if meta.AssetClass == spec.AssetKRXEquity && len(meta.TradableInstrumentKeys) > 0 && meta.Interner != nil {
		allETF := true
		for _, k := range meta.TradableInstrumentKeys {
			if id, ok := meta.Interner.InstrumentByKey(k); !ok || id.MarketType != spec.MarketETF {
				allETF = false
				break
			}
		}
		if allETF {
			return spec.LiquidityETFLP
		}
	}
	return spec.LiquidityVolumeCap
}
