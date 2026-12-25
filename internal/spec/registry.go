package spec

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"sort"
	"strings"
)

var (
	ErrUnknownVenue      = errors.New("spec: unknown venue")
	ErrUnknownInstrument = errors.New("spec: unknown instrument")
	ErrNoActiveListing   = errors.New("spec: no active listing at timestamp")
	ErrBoardRequired     = errors.New("spec: board required for dynamic KRX template")
)

const schemaVersion = 2

type instBoardKey struct {
	id    InstrumentID
	board Board
}

type Registry struct {
	venues        map[VenueID]VenueSpec
	instByKey     map[instBoardKey]InstrumentSpec
	instByID      map[InstrumentID][]InstrumentSpec
	listingsByKey map[instBoardKey][]effectiveSpan
}

func decodeSpecFile[T any](fsys fs.FS, name string) (T, error) {
	var out T
	data, err := fs.ReadFile(fsys, name)
	if err != nil {
		return out, fmt.Errorf("spec: read %s: %w", name, err)
	}
	if err := decodeStrictJSON(data, &out); err != nil {
		return out, fmt.Errorf("spec: %s: %w", name, err)
	}
	return out, nil
}

func LoadRegistry(specDir string) (*Registry, error) {
	return LoadRegistryFS(os.DirFS(specDir))
}

func LoadRegistryFS(fsys fs.FS) (*Registry, error) {
	vf, err := decodeSpecFile[venuesFile](fsys, "venues.json")
	if err != nil {
		return nil, err
	}
	inf, err := decodeSpecFile[instrumentsFile](fsys, "instruments.json")
	if err != nil {
		return nil, err
	}
	lf, err := decodeSpecFile[listingsFile](fsys, "listings.json")
	if err != nil {
		return nil, err
	}
	if vf.SchemaVersion != schemaVersion || inf.SchemaVersion != schemaVersion || lf.SchemaVersion != schemaVersion {
		return nil, fmt.Errorf("spec: unsupported schema_version (want %d)", schemaVersion)
	}
	return NewRegistry(vf.Venues, inf.Instruments, lf.Listings)
}

func NewRegistry(venues []VenueSpec, instruments []InstrumentSpec, listings []ListingSpec) (*Registry, error) {
	r := &Registry{
		venues:        make(map[VenueID]VenueSpec, len(venues)),
		instByKey:     make(map[instBoardKey]InstrumentSpec, len(instruments)),
		instByID:      make(map[InstrumentID][]InstrumentSpec, len(instruments)),
		listingsByKey: make(map[instBoardKey][]effectiveSpan, len(listings)),
	}
	if err := r.indexVenues(venues); err != nil {
		return nil, err
	}
	if err := r.indexInstruments(instruments); err != nil {
		return nil, err
	}
	if err := r.indexListings(listings); err != nil {
		return nil, err
	}
	return r, nil
}

func (r *Registry) indexVenues(venues []VenueSpec) error {
	for _, v := range venues {
		if err := validateVenueSpec(v); err != nil {
			return err
		}
		if _, dup := r.venues[v.VenueID]; dup {
			return fmt.Errorf("spec: duplicate venue %s", v.VenueID)
		}
		r.venues[v.VenueID] = v
	}
	return nil
}

func (r *Registry) indexInstruments(instruments []InstrumentSpec) error {
	for _, inst := range instruments {
		if err := validateInstrumentSpec(inst); err != nil {
			return err
		}
		if _, ok := r.venues[inst.InstrumentID.VenueID]; !ok {
			return fmt.Errorf("spec: instrument %s references unknown venue %s", inst.InstrumentID, inst.InstrumentID.VenueID)
		}
		key := instBoardKey{id: inst.InstrumentID, board: inst.Board}
		if _, dup := r.instByKey[key]; dup {
			return fmt.Errorf("spec: duplicate instrument (%s, %s)", inst.InstrumentID, inst.Board)
		}
		r.instByKey[key] = inst
		r.instByID[inst.InstrumentID] = append(r.instByID[inst.InstrumentID], inst)
	}
	return nil
}

func (r *Registry) indexListings(listings []ListingSpec) error {
	for _, l := range listings {
		v, ok := r.venues[l.InstrumentID.VenueID]
		if !ok {
			return fmt.Errorf("spec: listing %s references unknown venue", l.InstrumentID)
		}
		key := instBoardKey{id: l.InstrumentID, board: l.Board}
		if _, ok := r.instByKey[key]; !ok {
			return fmt.Errorf("spec: listing (%s, %s) has no matching instrument", l.InstrumentID, l.Board)
		}
		span, err := validateListingSpec(l, v)
		if err != nil {
			return err
		}
		r.listingsByKey[key] = append(r.listingsByKey[key], span)
	}
	return r.validateAllListingSpans()
}

func (r *Registry) validateAllListingSpans() error {
	for key, spans := range r.listingsByKey {
		sort.Slice(spans, func(i, j int) bool { return spans[i].fromUs < spans[j].fromUs })
		r.listingsByKey[key] = spans
		if err := validateSpanChain(key, spans); err != nil {
			return err
		}
	}
	return nil
}

func validateSpanChain(key instBoardKey, spans []effectiveSpan) error {
	first := spans[0].listing
	for i := 1; i < len(spans); i++ {
		prev := spans[i-1]
		cur := spans[i]
		if !prev.hasTo || cur.fromUs < prev.toUs {
			return fmt.Errorf("spec: overlapping effective spans for (%s, %s)", key.id, key.board)
		}
		if cur.listing.QuoteAsset != first.QuoteAsset || cur.listing.MarginAsset != first.MarginAsset {
			return fmt.Errorf("spec: immutable asset changed across spans for (%s, %s)", key.id, key.board)
		}
	}
	return nil
}

func (r *Registry) Venue(id VenueID) (VenueSpec, error) {
	v, ok := r.venues[id]
	if !ok {
		return VenueSpec{}, fmt.Errorf("%w: %s", ErrUnknownVenue, id)
	}
	return v, nil
}

type resolvedTarget struct {
	inst    InstrumentSpec
	key     instBoardKey
	isRT    bool
	finalID InstrumentID
}

func (r *Registry) resolveTarget(id InstrumentID, board Board) (resolvedTarget, error) {
	if err := id.Validate(); err != nil {
		return resolvedTarget{}, fmt.Errorf("%w: %w", ErrUnknownInstrument, err)
	}
	if strings.HasSuffix(id.NativeSymbol, ".RT") {
		return r.resolveRTTarget(id, board)
	}
	if id.NativeSymbol == "*" {
		return resolvedTarget{}, fmt.Errorf("%w: %s", ErrUnknownInstrument, id)
	}
	if list := r.instByID[id]; len(list) > 0 {
		return resolveStaticTarget(id, board, list)
	}
	return r.resolveDynamicKRXTarget(id, board)
}

func (r *Registry) resolveRTTarget(id InstrumentID, board Board) (resolvedTarget, error) {
	if id.MarketType != MarketEquity && id.MarketType != MarketETF {
		return resolvedTarget{}, fmt.Errorf("%w: %s", ErrUnknownInstrument, id)
	}
	baseSym := strings.TrimSuffix(id.NativeSymbol, ".RT")
	if baseSym == "" || strings.HasSuffix(baseSym, ".RT") {
		return resolvedTarget{}, fmt.Errorf("%w: %s", ErrUnknownInstrument, id)
	}
	baseID := InstrumentID{VenueID: id.VenueID, MarketType: id.MarketType, NativeSymbol: baseSym}
	base, err := r.resolveTarget(baseID, board)
	if err != nil {
		return resolvedTarget{}, err
	}
	base.inst.InstrumentID = id
	base.inst.BaseCurrency = AssetID(id.NativeSymbol)
	base.isRT = true
	base.finalID = id
	return base, nil
}

func resolveStaticTarget(id InstrumentID, board Board, list []InstrumentSpec) (resolvedTarget, error) {
	if len(list) == 1 && (board == "" || board == list[0].Board) {
		inst := list[0]
		return resolvedTarget{inst: inst, key: instBoardKey{id: id, board: inst.Board}, finalID: id}, nil
	}
	if len(list) > 1 && board == "" {
		return resolvedTarget{}, fmt.Errorf("%w: %s", ErrBoardRequired, id)
	}
	for _, entry := range list {
		if entry.Board == board {
			return resolvedTarget{inst: entry, key: instBoardKey{id: id, board: board}, finalID: id}, nil
		}
	}
	return resolvedTarget{}, fmt.Errorf("%w: (%s, %s)", ErrUnknownInstrument, id, board)
}

func (r *Registry) resolveDynamicKRXTarget(id InstrumentID, board Board) (resolvedTarget, error) {
	isKRXSym := id.VenueID == VenueIDKRX && (id.MarketType == MarketEquity || id.MarketType == MarketETF) && isKRX6CharSymbol(id.NativeSymbol)
	if !isKRXSym {
		return resolvedTarget{}, fmt.Errorf("%w: %s", ErrUnknownInstrument, id)
	}
	if board == "" {
		return resolvedTarget{}, fmt.Errorf("%w: %s", ErrBoardRequired, id)
	}
	tplID := InstrumentID{VenueID: VenueIDKRX, MarketType: id.MarketType, NativeSymbol: "*"}
	key := instBoardKey{id: tplID, board: board}
	tpl, ok := r.instByKey[key]
	if !ok {
		return resolvedTarget{}, fmt.Errorf("%w: (%s, %s)", ErrUnknownInstrument, id, board)
	}
	inst := tpl
	inst.InstrumentID = id
	inst.BaseCurrency = AssetID(id.NativeSymbol)
	if inst.UnderlyingCode == "*" || inst.UnderlyingCode == "" {
		inst.UnderlyingCode = id.NativeSymbol
	}
	return resolvedTarget{inst: inst, key: key, finalID: id}, nil
}

func (r *Registry) Instrument(id InstrumentID, board Board) (InstrumentSpec, error) {
	res, err := r.resolveTarget(id, board)
	if err != nil {
		return InstrumentSpec{}, err
	}
	return res.inst, nil
}

func materializeListing(src ListingSpec, res resolvedTarget) ListingSpec {
	out := src
	out.InstrumentID = res.finalID
	if res.isRT {
		out.MarginMode = MarginCashOnly
		out.AllowShort = false
	}
	return out
}

func (r *Registry) ListingAt(id InstrumentID, board Board, availUs int64) (ListingSpec, error) {
	res, err := r.resolveTarget(id, board)
	if err != nil {
		return ListingSpec{}, err
	}
	for _, span := range r.listingsByKey[res.key] {
		if availUs >= span.fromUs && (!span.hasTo || availUs < span.toUs) {
			return materializeListing(span.listing, res), nil
		}
	}
	return ListingSpec{}, fmt.Errorf("%w: (%s, %s) at %d", ErrNoActiveListing, id, board, availUs)
}

func (r *Registry) ListingsInRange(id InstrumentID, board Board, fromUs, toUs int64) ([]ListingSpec, error) {
	if fromUs > toUs {
		return nil, fmt.Errorf("spec: reversed range [%d, %d]", fromUs, toUs)
	}
	res, err := r.resolveTarget(id, board)
	if err != nil {
		return nil, err
	}
	var out []ListingSpec
	for _, span := range r.listingsByKey[res.key] {
		overlaps := span.fromUs < toUs && (!span.hasTo || span.toUs > fromUs)
		if fromUs == toUs {
			overlaps = span.fromUs <= fromUs && (!span.hasTo || span.toUs > fromUs)
		}
		if overlaps {
			out = append(out, materializeListing(span.listing, res))
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%w: (%s, %s) in [%d, %d]", ErrNoActiveListing, id, board, fromUs, toUs)
	}
	return out, nil
}
