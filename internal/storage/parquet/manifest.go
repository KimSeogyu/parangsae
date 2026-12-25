package parquet

import (
	"bytes"
	"cmp"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"iter"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

const (
	manifestSchemaVersion        = 2
	maxInMemoryFacts             = 262_144
	tradableKindMask      uint32 = 1<<timeline.FactBar | 1<<timeline.FactQuoteL1 | 1<<timeline.FactTradeTick |
		1<<timeline.FactBookL2Snapshot | 1<<timeline.FactBookL2Delta | 1<<timeline.FactMarkIndex | 1<<timeline.FactFundingRate | 1<<timeline.FactDisclosure
)

var (
	errInvalidManifest      = errors.New("parquet: invalid manifest")
	ErrManifestMetaMismatch = errors.New("parquet: incoming metadata does not match existing manifest")
	ErrDuplicateFact        = errors.New("parquet: duplicate (instrument, kind, avail_us, event_us, discriminator)")
	partitionPathRegex      = regexp.MustCompile(`^partitions/[a-z0-9_]+/[0-9]{4}-[0-9]{2}\.parquet$`)
)

type WriteMeta struct {
	Split, BarInterval, HoldoutStart, HoldoutEnd string
	AssetClass                                   spec.AssetClass
	Interner                                     spec.InstrumentInterner
	QuarantinedDisclosures                       []forward.QuarantinedDisclosureMeta
}

type summaryTracker struct {
	kinds              map[timeline.FactKind]bool
	series, rceptNos   map[string]bool
	discKeys, tradable map[uint32]bool
}

type partitionEntry struct {
	Kind, Month, Path, SHA256        string
	RowCount, MinAvailUs, MaxAvailUs int64
}

type manifestDoc struct {
	SchemaVersion            int                                 `json:"schema_version"`
	Split                    string                              `json:"split"`
	AssetClass               spec.AssetClass                     `json:"asset_class"`
	BarInterval              string                              `json:"bar_interval"`
	CreatedAtUTC             string                              `json:"created_at_utc"`
	HoldoutStart             string                              `json:"holdout_start,omitempty"`
	HoldoutEnd               string                              `json:"holdout_end,omitempty"`
	Instruments              []spec.InternedInstrument           `json:"instruments"`
	PresentKinds             []string                            `json:"present_kinds"`
	SeriesIDs                []string                            `json:"series_ids"`
	DisclosureRceptNos       []string                            `json:"disclosure_rcept_nos"`
	DisclosureInstrumentKeys []uint32                            `json:"disclosure_instrument_keys"`
	QuarantinedDisclosures   []forward.QuarantinedDisclosureMeta `json:"quarantined_disclosures"`
	TradableInstrumentKeys   []uint32                            `json:"tradable_instrument_keys"`
	MinAvailUs               int64                               `json:"min_avail_us"`
	MaxAvailUs               int64                               `json:"max_avail_us"`
	Partitions               []partitionEntry                    `json:"partitions"`
}

type manifestInterner struct {
	byKey   map[uint32]spec.InstrumentID
	byID    map[spec.InstrumentID]uint32
	boards  map[spec.InstrumentID]spec.Board
	entries []spec.InternedInstrument
}

func newManifestInterner(entries []spec.InternedInstrument) (*manifestInterner, error) {
	m := &manifestInterner{
		byKey: make(map[uint32]spec.InstrumentID, len(entries)), byID: make(map[spec.InstrumentID]uint32, len(entries)),
		boards: make(map[spec.InstrumentID]spec.Board, len(entries)), entries: slices.Clone(entries),
	}
	for _, e := range entries {
		if e.Key == 0 || e.ID.Validate() != nil || !e.Board.Valid() || m.byID[e.ID] != 0 || !m.byKey[e.Key].IsZero() {
			return nil, fmt.Errorf("%w: invalid or duplicate instrument %+v", errInvalidManifest, e)
		}
		m.byKey[e.Key], m.byID[e.ID], m.boards[e.ID] = e.ID, e.Key, e.Board
	}
	slices.SortFunc(m.entries, func(a, b spec.InternedInstrument) int { return cmp.Compare(a.Key, b.Key) })
	return m, nil
}

func (m *manifestInterner) InstrumentByKey(k uint32) (spec.InstrumentID, bool) {
	id, ok := m.byKey[k]
	return id, ok
}
func (m *manifestInterner) KeyFor(id spec.InstrumentID) (uint32, bool) {
	k, ok := m.byID[id]
	return k, ok
}
func (m *manifestInterner) BoardFor(id spec.InstrumentID) (spec.Board, bool) {
	b, ok := m.boards[id]
	return b, ok
}
func (m *manifestInterner) Entries() []spec.InternedInstrument { return slices.Clone(m.entries) }

func validateSplitAndWindow(split, startRaw, endRaw string) error {
	if split == "dev" && startRaw == "" && endRaw == "" {
		return nil
	}
	sd, err1 := timeline.ParseDate(startRaw)
	ed, err2 := timeline.ParseDate(endRaw)
	if split != "holdout" || err1 != nil || err2 != nil || sd.After(ed) {
		return fmt.Errorf("%w: invalid split/window %q", errInvalidManifest, split)
	}
	return nil
}

func openRegularNoFollow(path string) (*os.File, os.FileInfo, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, nil, err
	}
	info, statErr := f.Stat()
	if statErr == nil && info.Mode().IsRegular() {
		return f, info, nil
	}
	_ = f.Close()
	return nil, nil, errors.Join(statErr, fmt.Errorf("%w: %s is not regular", errInvalidManifest, path))
}

func checkNoSymlinkSubdirs(baseDir, relPath string) error {
	cur := baseDir
	for _, p := range strings.Split(filepath.ToSlash(relPath), "/")[:2] {
		cur = filepath.Join(cur, p)
		if info, err := os.Lstat(cur); err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return errors.Join(err, fmt.Errorf("%w: invalid dir %s", errInvalidManifest, cur))
		}
	}
	return nil
}

func readAndValidateManifest(manifestPath string) (manifestDoc, forward.ManifestMeta, error) {
	f, _, err := openRegularNoFollow(manifestPath)
	if err != nil {
		return manifestDoc{}, forward.ManifestMeta{}, err
	}
	raw, readErr := io.ReadAll(f)
	if err := errors.Join(readErr, f.Close()); err != nil {
		return manifestDoc{}, forward.ManifestMeta{}, err
	}
	dec, trailing := json.NewDecoder(bytes.NewReader(raw)), any(nil)
	dec.DisallowUnknownFields()
	var doc manifestDoc
	if err := dec.Decode(&doc); err != nil || dec.Decode(&trailing) != io.EOF {
		return manifestDoc{}, forward.ManifestMeta{}, fmt.Errorf("%w: malformed json", errInvalidManifest)
	}
	if doc.SchemaVersion != manifestSchemaVersion {
		return manifestDoc{}, forward.ManifestMeta{}, fmt.Errorf("%w: invalid schema_version", errInvalidManifest)
	}
	if err := validateWriteMeta(WriteMeta{Split: doc.Split, BarInterval: doc.BarInterval, HoldoutStart: doc.HoldoutStart, HoldoutEnd: doc.HoldoutEnd, AssetClass: doc.AssetClass}); err != nil {
		return manifestDoc{}, forward.ManifestMeta{}, err
	}
	interner, err := newManifestInterner(doc.Instruments)
	if err != nil {
		return manifestDoc{}, forward.ManifestMeta{}, err
	}
	presentKinds, err := parsePresentKindsAndPartitions(doc)
	if err != nil {
		return manifestDoc{}, forward.ManifestMeta{}, err
	}
	return doc, forward.ManifestMeta{
		ManifestSHA256: forward.SHA256Bytes(raw), Split: doc.Split, AssetClass: doc.AssetClass, BarInterval: doc.BarInterval,
		HoldoutStart: doc.HoldoutStart, HoldoutEnd: doc.HoldoutEnd, Interner: interner, PresentKinds: presentKinds,
		SeriesIDs: slices.Clone(doc.SeriesIDs), DisclosureRceptNos: slices.Clone(doc.DisclosureRceptNos),
		DisclosureInstrumentKeys: slices.Clone(doc.DisclosureInstrumentKeys), QuarantinedDisclosures: cloneQuarantined(doc.QuarantinedDisclosures),
		TradableInstrumentKeys: slices.Clone(doc.TradableInstrumentKeys), MinAvailUs: doc.MinAvailUs, MaxAvailUs: doc.MaxAvailUs,
	}, nil
}

func parsePresentKindsAndPartitions(doc manifestDoc) ([]timeline.FactKind, error) {
	presentKinds := make([]timeline.FactKind, 0, len(doc.PresentKinds))
	for _, n := range doc.PresentKinds {
		k, err := timeline.ParseFactKind(n)
		if err != nil || !isParquetFactKind(k) {
			return nil, fmt.Errorf("%w: present_kind %q", errInvalidManifest, n)
		}
		presentKinds = append(presentKinds, k)
	}
	seen := make(map[string]bool, len(doc.Partitions))
	for _, p := range doc.Partitions {
		if err := validatePartitionEntry(p, seen); err != nil {
			return nil, err
		}
	}
	return presentKinds, nil
}

func validatePartitionEntry(p partitionEntry, seen map[string]bool) error {
	k, err := timeline.ParseFactKind(p.Kind)
	_, hexErr := hex.DecodeString(p.SHA256)
	badStats := p.RowCount <= 0 || p.MinAvailUs <= 0 || p.MaxAvailUs < p.MinAvailUs || seen[p.Path]
	badPath := !filepath.IsLocal(p.Path) || !partitionPathRegex.MatchString(p.Path) || p.Path != "partitions/"+p.Kind+"/"+p.Month+".parquet"
	if err != nil || !isParquetFactKind(k) || badPath || len(p.SHA256) != 64 || strings.ToLower(p.SHA256) != p.SHA256 || hexErr != nil || badStats {
		return fmt.Errorf("%w: invalid partition %q", errInvalidManifest, p.Path)
	}
	seen[p.Path] = true
	return nil
}

func cloneQuarantined(src []forward.QuarantinedDisclosureMeta) []forward.QuarantinedDisclosureMeta {
	out := make([]forward.QuarantinedDisclosureMeta, len(src))
	for i, q := range src {
		out[i] = forward.QuarantinedDisclosureMeta{RceptNo: q.RceptNo, Family: q.Family, UnreadFields: slices.Clone(q.UnreadFields)}
	}
	return out
}

func validateWriteMeta(meta WriteMeta) error {
	if !meta.AssetClass.Valid() || !slices.Contains([]string{"1m", "5m", "15m", "1h", "1d"}, meta.BarInterval) {
		return fmt.Errorf("%w: invalid asset_class or bar_interval", forward.ErrInvalidEntry)
	}
	return validateSplitAndWindow(meta.Split, meta.HoldoutStart, meta.HoldoutEnd)
}

func mergeQuarantined(a, b []forward.QuarantinedDisclosureMeta) []forward.QuarantinedDisclosureMeta {
	seen := make(map[string]forward.QuarantinedDisclosureMeta, len(a)+len(b))
	for _, q := range slices.Concat(a, b) {
		k := q.RceptNo + "\x00" + q.Family
		m := make(map[string]bool, len(seen[k].UnreadFields)+len(q.UnreadFields))
		addSet(m, seen[k].UnreadFields)
		addSet(m, q.UnreadFields)
		seen[k] = forward.QuarantinedDisclosureMeta{RceptNo: q.RceptNo, Family: q.Family, UnreadFields: nonNilSorted(maps.Keys(m))}
	}
	return slices.SortedFunc(maps.Values(seen), func(x, y forward.QuarantinedDisclosureMeta) int {
		return cmp.Or(strings.Compare(x.RceptNo, y.RceptNo), strings.Compare(x.Family, y.Family))
	})
}

func addSet[K comparable](m map[K]bool, items []K) {
	for _, item := range items {
		m[item] = true
	}
}
func newSummaryTracker() summaryTracker {
	return summaryTracker{kinds: map[timeline.FactKind]bool{}, series: map[string]bool{}, rceptNos: map[string]bool{}, discKeys: map[uint32]bool{}, tradable: map[uint32]bool{}}
}

func (s *summaryTracker) seedFromManifest(doc manifestDoc, kinds []timeline.FactKind) {
	addSet(s.kinds, kinds)
	addSet(s.series, doc.SeriesIDs)
	addSet(s.rceptNos, doc.DisclosureRceptNos)
	addSet(s.discKeys, doc.DisclosureInstrumentKeys)
	addSet(s.tradable, doc.TradableInstrumentKeys)
}

func (s *summaryTracker) record(f timeline.Fact, interner spec.InstrumentInterner) {
	s.kinds[f.Kind] = true
	switch f.Kind {
	case timeline.FactSeries:
		if sm, ok := f.SeriesMeta(); ok && sm.Series != "" {
			s.series[sm.Series] = true
		}
	case timeline.FactDisclosure:
		s.recordDisclosure(f)
	}
	if f.InstrumentKey > 0 && (tradableKindMask&(1<<f.Kind)) != 0 && interner != nil {
		if id, ok := interner.InstrumentByKey(f.InstrumentKey); ok && id.VenueID != spec.VenueIDFX && id.VenueID != spec.VenueIDRegime && !strings.HasSuffix(id.NativeSymbol, ".RT") {
			s.tradable[f.InstrumentKey] = true
		}
	}
}

func (s *summaryTracker) recordDisclosure(f timeline.Fact) {
	if dm, ok := f.DisclosureMeta(); ok {
		for _, r := range []string{dm.RceptNo, dm.Supersedes} {
			if r != "" {
				s.rceptNos[r] = true
			}
		}
	}
	if f.InstrumentKey > 0 {
		s.discKeys[f.InstrumentKey] = true
	}
}

func (s *summaryTracker) buildDoc(meta WriteMeta, interner spec.InstrumentInterner, parts []partitionEntry) manifestDoc {
	kinds := nonNilSorted(maps.Keys(s.kinds))
	kindNames := make([]string, len(kinds))
	for i, k := range kinds {
		kindNames[i] = k.String()
	}
	var minAvail, maxAvail int64
	for _, p := range parts {
		if minAvail == 0 || p.MinAvailUs < minAvail {
			minAvail = p.MinAvailUs
		}
		maxAvail = max(maxAvail, p.MaxAvailUs)
	}
	slices.SortFunc(parts, func(a, b partitionEntry) int { return strings.Compare(a.Path, b.Path) })
	entries := append([]spec.InternedInstrument{}, interner.Entries()...)
	parts = append([]partitionEntry{}, parts...)
	return manifestDoc{
		manifestSchemaVersion, meta.Split, meta.AssetClass, meta.BarInterval, time.Now().UTC().Format(time.RFC3339),
		meta.HoldoutStart, meta.HoldoutEnd, entries, kindNames, nonNilSorted(maps.Keys(s.series)),
		nonNilSorted(maps.Keys(s.rceptNos)), nonNilSorted(maps.Keys(s.discKeys)),
		cloneQuarantined(meta.QuarantinedDisclosures), nonNilSorted(maps.Keys(s.tradable)), minAvail, maxAvail, parts,
	}
}

func nonNilSorted[T cmp.Ordered](seq iter.Seq[T]) []T {
	out := slices.Sorted(seq)
	if out == nil {
		return []T{}
	}
	return out
}
