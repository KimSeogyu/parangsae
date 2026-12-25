package parangsae

import (
	"cmp"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func buildMemoryDataset(cfg BacktestConfig, reg *spec.Registry, reqAC spec.AssetClass) ([]timeline.Fact, forward.ManifestMeta, error) {
	interner := spec.NewMutableInternerFrom(nil)
	type stampedFact struct {
		fact timeline.Fact
		id   string
	}
	items := make([]stampedFact, 0, len(cfg.Facts))
	for _, f := range cfg.Facts {
		key, err := internFacadeInstrument(f.id, cfg.Boards, reg, interner)
		if err != nil {
			return nil, forward.ManifestMeta{}, err
		}
		raw := f.raw
		raw.InstrumentKey = key
		items = append(items, stampedFact{raw, toSpecID(f.id).String()})
	}
	slices.SortStableFunc(items, func(a, b stampedFact) int {
		return compareTimelineFacts(a.fact, b.fact, a.id, b.id)
	})
	tlFacts := make([]timeline.Fact, len(items))
	for i, it := range items {
		if i > 0 && isDuplicateFact(items[i-1].fact, it.fact, items[i-1].id, it.id) {
			return nil, forward.ManifestMeta{}, fmt.Errorf("parangsae: duplicate fact for %s at %d", it.id, it.fact.TS.SourceAvailable)
		}
		tlFacts[i] = it.fact
		tlFacts[i].TS.IngestSeq = uint64(i + 1)
	}
	meta, err := summarizeMemoryMeta(memoryMetaReq{tlFacts, interner, cfg.BarInterval, reqAC, reg})
	if err != nil {
		return nil, forward.ManifestMeta{}, err
	}
	meta.ManifestSHA256 = computeMemoryManifestSHA256(meta, tlFacts)
	return tlFacts, meta, nil
}

type memoryMetaReq struct {
	facts       []timeline.Fact
	interner    spec.InstrumentInterner
	barInterval string
	reqAC       spec.AssetClass
	reg         *spec.Registry
}

func internFacadeInstrument(id InstrumentID, boards map[InstrumentID]string, reg *spec.Registry, interner spec.MutableInterner) (uint32, error) {
	sid := toSpecID(id)
	if sid.IsZero() {
		return 0, nil
	}
	if sid.VenueID == spec.VenueIDFX {
		return interner.Intern(sid, spec.BoardFX), nil
	}
	if sid.VenueID == spec.VenueIDRegime {
		return interner.Intern(sid, ""), nil
	}
	inst, err := reg.Instrument(sid, spec.Board(boards[id]))
	if err != nil {
		return 0, err
	}
	return interner.Intern(sid, inst.Board), nil
}

func compareTimelineFacts(a, b timeline.Fact, idA, idB string) int {
	return cmp.Or(
		cmp.Compare(a.TS.SourceAvailable, b.TS.SourceAvailable),
		cmp.Compare(timeline.FactKindPriority(a.Kind), timeline.FactKindPriority(b.Kind)),
		cmp.Compare(a.TS.SourceEvent, b.TS.SourceEvent),
		strings.Compare(idA, idB),
		strings.Compare(timeline.FactDiscriminator(a), timeline.FactDiscriminator(b)),
		cmp.Compare(a.TS.IngestSeq, b.TS.IngestSeq),
	)
}

func isDuplicateFact(a, b timeline.Fact, idA, idB string) bool {
	return idA == idB && a.Kind == b.Kind && a.TS.SourceAvailable == b.TS.SourceAvailable &&
		a.TS.SourceEvent == b.TS.SourceEvent && timeline.FactDiscriminator(a) == timeline.FactDiscriminator(b)
}

func summarizeMemoryMeta(req memoryMetaReq) (forward.ManifestMeta, error) {
	kindSet, seriesSet, tradableSet := map[timeline.FactKind]bool{}, map[string]bool{}, map[uint32]bool{}
	var minUs, maxUs int64
	for _, f := range req.facts {
		kindSet[f.Kind] = true
		if minUs == 0 || f.TS.SourceAvailable < minUs {
			minUs = f.TS.SourceAvailable
		}
		maxUs = max(maxUs, f.TS.SourceAvailable)
		if sm, ok := f.SeriesMeta(); ok && sm.Series != "" {
			seriesSet[sm.Series] = true
		}
		if f.InstrumentKey > 0 && isTradableKind(f.Kind) && isTradableInstrumentKey(req.interner, f.InstrumentKey) {
			tradableSet[f.InstrumentKey] = true
		}
	}
	meta := forward.ManifestMeta{
		Split: "dev", AssetClass: req.reqAC, BarInterval: req.barInterval, Interner: req.interner,
		PresentKinds: slices.Sorted(maps.Keys(kindSet)), SeriesIDs: slices.Sorted(maps.Keys(seriesSet)),
		TradableInstrumentKeys: slices.Sorted(maps.Keys(tradableSet)), MinAvailUs: minUs, MaxAvailUs: maxUs,
	}
	ac, err := resolveAssetClass(req.reqAC, meta, req.reg)
	meta.AssetClass = ac
	return meta, err
}

func isTradableInstrumentKey(interner spec.InstrumentInterner, key uint32) bool {
	id, ok := interner.InstrumentByKey(key)
	return ok && id.VenueID != spec.VenueIDFX && id.VenueID != spec.VenueIDRegime
}

func isTradableKind(k timeline.FactKind) bool {
	return k == timeline.FactBar || k == timeline.FactQuoteL1 || k == timeline.FactTradeTick ||
		k == timeline.FactBookL2Snapshot || k == timeline.FactBookL2Delta ||
		k == timeline.FactMarkIndex || k == timeline.FactFundingRate || k == timeline.FactDisclosure
}

type memoryMetaDTO struct {
	Split                  string                    `json:"split"`
	AssetClass             spec.AssetClass           `json:"asset_class"`
	BarInterval            string                    `json:"bar_interval"`
	Instruments            []spec.InternedInstrument `json:"instruments"`
	PresentKinds           []timeline.FactKind       `json:"present_kinds"`
	SeriesIDs              []string                  `json:"series_ids"`
	TradableInstrumentKeys []uint32                  `json:"tradable_instrument_keys"`
	MinAvailUs             int64                     `json:"min_avail_us"`
	MaxAvailUs             int64                     `json:"max_avail_us"`
}

func computeMemoryManifestSHA256(meta forward.ManifestMeta, facts []timeline.Fact) string {
	dto := memoryMetaDTO{
		meta.Split, meta.AssetClass, meta.BarInterval, meta.Interner.Entries(),
		meta.PresentKinds, meta.SeriesIDs, meta.TradableInstrumentKeys, meta.MinAvailUs, meta.MaxAvailUs,
	}
	raw, _ := json.Marshal(dto)
	canon, _ := forward.CanonicalJSONBytes(raw)
	sh := sha256.New()
	for _, f := range facts {
		writeFactDigestBytes(sh, f)
	}
	factsSum := sh.Sum(nil)
	tot := sha256.New()
	tot.Write(canon)
	tot.Write(factsSum)
	return hex.EncodeToString(tot.Sum(nil))
}

func writeFactDigestBytes(w interface{ Write([]byte) (int, error) }, f timeline.Fact) {
	var hdr [39]byte
	binary.BigEndian.PutUint64(hdr[0:8], uint64(f.TS.SourceEvent))
	binary.BigEndian.PutUint64(hdr[8:16], uint64(f.TS.SourceAvailable))
	binary.BigEndian.PutUint64(hdr[16:24], uint64(f.TS.LocalReceived))
	binary.BigEndian.PutUint64(hdr[24:32], f.TS.IngestSeq)
	binary.BigEndian.PutUint32(hdr[32:36], f.InstrumentKey)
	binary.BigEndian.PutUint16(hdr[36:38], f.Flags)
	hdr[38] = byte(f.Kind)
	_, _ = w.Write(hdr[:])
	for i := range f.Slots {
		b := f.Slots[i].Bytes16()
		_, _ = w.Write(b[:])
	}
	writeFactAuxDigest(w, f)
}

func writeFactAuxDigest(w interface{ Write([]byte) (int, error) }, f timeline.Fact) {
	if sm, ok := f.SeriesMeta(); ok {
		b, _ := json.Marshal(sm)
		_, _ = w.Write(b)
		return
	}
	if ca, ok := f.CorpActionData(); ok {
		b, _ := json.Marshal(ca)
		_, _ = w.Write(b)
		return
	}
	if bk, ok := f.BookL2(); ok {
		b, _ := json.Marshal(bk)
		_, _ = w.Write(b)
		return
	}
	if dm, ok := f.DisclosureMeta(); ok {
		b, _ := json.Marshal(dm)
		_, _ = w.Write(b)
		raw, _ := f.DisclosureJSON()
		_, _ = w.Write(raw)
	}
}

func resolveAssetClass(reqAC spec.AssetClass, meta forward.ManifestMeta, reg *spec.Registry) (spec.AssetClass, error) {
	if reqAC != "" {
		if !reqAC.Valid() {
			return "", fmt.Errorf("parangsae: invalid AssetClass %q", reqAC)
		}
		return reqAC, nil
	}
	if meta.AssetClass != "" {
		return meta.AssetClass, nil
	}
	return inferAssetClass(meta, reg)
}

func inferAssetClass(meta forward.ManifestMeta, reg *spec.Registry) (spec.AssetClass, error) {
	var inferred spec.AssetClass
	for _, k := range meta.TradableInstrumentKeys {
		inst, ok, err := lookupTradableSpec(meta.Interner, reg, k)
		if err != nil {
			return "", err
		}
		if ok && inferred != "" && inferred != inst.AssetClass {
			return "", errors.New("parangsae: mixed asset classes require explicit AssetClass")
		}
		if ok {
			inferred = inst.AssetClass
		}
	}
	if inferred == "" {
		return "", errors.New("parangsae: cannot infer AssetClass with zero tradable instruments")
	}
	return inferred, nil
}

func lookupTradableSpec(in spec.InstrumentInterner, reg *spec.Registry, key uint32) (spec.InstrumentSpec, bool, error) {
	id, ok := in.InstrumentByKey(key)
	if !ok {
		return spec.InstrumentSpec{}, false, nil
	}
	b, _ := in.BoardFor(id)
	inst, err := reg.Instrument(id, b)
	return inst, err == nil, err
}

func parseInitialCapitalMap(raw map[Realm]map[string]string) (map[spec.Realm]map[spec.AssetID]fixed.Int128, error) {
	if len(raw) == 0 {
		return nil, errors.New("parangsae: InitialCapital required")
	}
	out := make(map[spec.Realm]map[spec.AssetID]fixed.Int128, len(raw))
	for r, assets := range raw {
		sr, err := toSpecRealm(r)
		if err != nil {
			return nil, err
		}
		m := make(map[spec.AssetID]fixed.Int128, len(assets))
		for asset, amtStr := range assets {
			amt, err := parseDec(amtStr, false)
			if err != nil {
				return nil, fmt.Errorf("parangsae: initial capital %s/%s: %w", sr, asset, err)
			}
			m[spec.AssetID(asset)] = amt
		}
		out[sr] = m
	}
	return out, nil
}

func parseInstrumentRealmsMap(raw map[InstrumentID]Realm) (map[spec.InstrumentID]spec.Realm, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	out := make(map[spec.InstrumentID]spec.Realm, len(raw))
	for id, r := range raw {
		sid := toSpecID(id)
		sr, err := toSpecRealm(r)
		if err != nil || sid.Validate() != nil {
			return nil, fmt.Errorf("parangsae: invalid InstrumentRealms mapping %s -> %s", sid, sr)
		}
		out[sid] = sr
	}
	return out, nil
}

func resolveDefaultRealm(raw Realm, initCap map[spec.Realm]map[spec.AssetID]fixed.Int128, meta forward.ManifestMeta) (spec.Realm, error) {
	if raw != (Realm{}) {
		return toSpecRealm(raw)
	}
	if len(initCap) == 1 {
		for r := range initCap {
			return r, nil
		}
	}
	if len(initCap) > 1 {
		return spec.Realm{}, errors.New("parangsae: DefaultRealm required for multi-realm runs")
	}
	var venue spec.VenueID
	for _, k := range meta.TradableInstrumentKeys {
		if id, ok := meta.Interner.InstrumentByKey(k); ok {
			if venue != "" && venue != id.VenueID {
				return spec.Realm{}, errors.New("parangsae: DefaultRealm required for multi-venue runs")
			}
			venue = id.VenueID
		}
	}
	return toSpecRealm(Realm{string(spec.EnvBacktest), string(venue), "default"})
}
