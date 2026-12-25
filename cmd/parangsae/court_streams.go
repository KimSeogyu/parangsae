package main

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strings"

	"github.com/KimSeogyu/parangsae"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

var errEventSelectedManifest = errors.New("cross-sectional strategy refuses an event-selected manifest with disclosures")

func singleTradableVenue(meta forward.ManifestMeta) (spec.VenueID, error) {
	if meta.Interner == nil {
		return "", errors.New("manifest missing interner")
	}
	venues := make(map[spec.VenueID]bool)
	for _, entry := range meta.Interner.Entries() {
		id := entry.ID
		if id.VenueID == "" || id.VenueID == spec.VenueIDFX || id.VenueID == spec.VenueIDRegime {
			continue
		}
		venues[id.VenueID] = true
	}
	if len(venues) != 1 {
		return "", fmt.Errorf("--initial-capital shorthand <asset>:<amount> requires a single-venue manifest (found %d venues); use <venue>:<account>:<asset>:<amount>", len(venues))
	}
	for v := range venues {
		return v, nil
	}
	return "", errors.New("unreachable")
}

type capitalEntry struct {
	realm  spec.Realm
	asset  spec.AssetID
	amount fixed.Int128
}

type parsedCapitalRealms struct {
	defaultRealm     spec.Realm
	instrumentRealms map[spec.InstrumentID]spec.Realm
	initialCapital   map[spec.Realm]map[spec.AssetID]fixed.Int128
}

func parseCapitalEntry(raw string, shorthandVenue spec.VenueID) (capitalEntry, error) {
	parts := strings.Split(strings.TrimSpace(raw), ":")
	var venue spec.VenueID
	var acct, assetRaw, amtRaw string
	switch len(parts) {
	case 2:
		if shorthandVenue == "" {
			return capitalEntry{}, errors.New("--initial-capital shorthand <asset>:<amount> forbidden on multi-venue manifest")
		}
		venue, acct, assetRaw, amtRaw = shorthandVenue, "default", parts[0], parts[1]
	case 4:
		venue, acct, assetRaw, amtRaw = spec.VenueID(strings.TrimSpace(parts[0])), strings.TrimSpace(parts[1]), parts[2], parts[3]
	default:
		return capitalEntry{}, fmt.Errorf("invalid --initial-capital %q: want <venue>:<account>:<asset>:<amount> or <asset>:<amount>", raw)
	}
	realm := spec.Realm{Env: spec.EnvBacktest, VenueID: venue, AccountID: acct}
	if err := realm.Validate(); err != nil {
		return capitalEntry{}, fmt.Errorf("invalid realm in --initial-capital %q: %w", raw, err)
	}
	asset := spec.AssetID(strings.TrimSpace(assetRaw))
	amt, err := fixed.ParseInt128(amtRaw)
	if asset == "" || err != nil || amt.Sign() <= 0 {
		return capitalEntry{}, fmt.Errorf("invalid asset/amount in --initial-capital %q", raw)
	}
	return capitalEntry{realm: realm, asset: asset, amount: amt}, nil
}

func parseCapitalAndRealms(capFlags, realmFlags []string, metas ...forward.ManifestMeta) (parsedCapitalRealms, error) {
	shorthandVenue, err := singleTradableVenue(metas[0])
	if err != nil {
		shorthandVenue = ""
	}
	capitals := make(map[spec.Realm]map[spec.AssetID]fixed.Int128)
	var firstRealm spec.Realm
	for _, raw := range capFlags {
		entry, err := parseCapitalEntry(raw, shorthandVenue)
		if err != nil {
			return parsedCapitalRealms{}, err
		}
		if capitals[entry.realm] == nil {
			capitals[entry.realm] = make(map[spec.AssetID]fixed.Int128)
			if firstRealm == (spec.Realm{}) {
				firstRealm = entry.realm
			}
		}
		if _, dup := capitals[entry.realm][entry.asset]; dup {
			return parsedCapitalRealms{}, fmt.Errorf("duplicate --initial-capital for %s %s", entry.realm.String(), entry.asset)
		}
		capitals[entry.realm][entry.asset] = entry.amount
	}
	instRealms, err := parseRealmMapFlags(realmFlags, capitals)
	if err != nil {
		return parsedCapitalRealms{}, err
	}
	if len(capitals) > 1 {
		if err := requireAllTradableMapped(instRealms, metas...); err != nil {
			return parsedCapitalRealms{}, err
		}
	}
	return parsedCapitalRealms{defaultRealm: firstRealm, instrumentRealms: instRealms, initialCapital: capitals}, nil
}

func parseRealmMapFlags(realmFlags []string, capitals map[spec.Realm]map[spec.AssetID]fixed.Int128) (map[spec.InstrumentID]spec.Realm, error) {
	if len(realmFlags) == 0 {
		return nil, nil
	}
	out := make(map[spec.InstrumentID]spec.Realm, len(realmFlags))
	for _, raw := range realmFlags {
		lhs, rhs, ok := strings.Cut(raw, "=")
		v, a, ok2 := strings.Cut(rhs, ":")
		if !ok || !ok2 {
			return nil, fmt.Errorf("invalid --realm-map %q: want <instrument_id>=<venue>:<account>", raw)
		}
		id, err := spec.ParseInstrumentID(lhs)
		if err != nil {
			return nil, fmt.Errorf("invalid instrument in --realm-map %q: %w", raw, err)
		}
		realm := spec.Realm{Env: spec.EnvBacktest, VenueID: spec.VenueID(strings.TrimSpace(v)), AccountID: strings.TrimSpace(a)}
		if err := realm.Validate(); err != nil {
			return nil, fmt.Errorf("invalid realm in --realm-map %q: %w", raw, err)
		}
		if _, exists := out[id]; exists {
			return nil, fmt.Errorf("duplicate --realm-map for %s", id.String())
		}
		if capitals[realm] == nil {
			return nil, fmt.Errorf("--realm-map target %s has no --initial-capital", realm.String())
		}
		out[id] = realm
	}
	return out, nil
}

func requireAllTradableMapped(instRealms map[spec.InstrumentID]spec.Realm, metas ...forward.ManifestMeta) error {
	for _, m := range metas {
		if m.Interner == nil {
			continue
		}
		for _, k := range m.TradableInstrumentKeys {
			id, ok := m.Interner.InstrumentByKey(k)
			if !ok {
				continue
			}
			if _, mapped := instRealms[id]; !mapped {
				return fmt.Errorf("unmapped tradable instrument %s with multiple --initial-capital realms; add --realm-map", id.String())
			}
		}
	}
	return nil
}

func refuseUnsuitableManifest(desc strategyDescriptor, devMeta forward.ManifestMeta, holdMeta *forward.ManifestMeta) error {
	if !desc.RanksWholeStream {
		return nil
	}
	checkOne := func(flag string, m forward.ManifestMeta) error {
		if len(m.DisclosureRceptNos) > 0 || len(m.DisclosureInstrumentKeys) > 0 || slices.Contains(m.PresentKinds, timeline.FactDisclosure) {
			return fmt.Errorf("%w: %s carries disclosures (%s)", errEventSelectedManifest, flag, desc.CLIKey)
		}
		return nil
	}
	if err := checkOne("--dev-manifest", devMeta); err != nil {
		return err
	}
	if holdMeta != nil {
		return checkOne("--holdout-manifest", *holdMeta)
	}
	return nil
}

func logQuarantinedManifest(logger *slog.Logger, flag string, m forward.ManifestMeta) {
	if len(m.QuarantinedDisclosures) > 0 {
		logger.Warn("manifest contains quarantined unreadable disclosures", "flag", flag, "count", len(m.QuarantinedDisclosures), "quarantined", m.QuarantinedDisclosures)
	}
}

func loadManifestInputs(cf courtFlags, fac forward.FactIteratorFactory, logger *slog.Logger) (forward.ManifestMeta, *forward.ManifestMeta, int) {
	devMeta, err := fac.InspectManifest(cf.devManifest)
	if err != nil {
		logger.Error("inspect --dev-manifest failed", "err", err)
		return forward.ManifestMeta{}, nil, 1
	}
	logQuarantinedManifest(logger, "--dev-manifest", devMeta)
	if strings.TrimSpace(cf.holdoutManifest) == "" {
		return devMeta, nil, 0
	}
	hm, err := fac.InspectManifest(cf.holdoutManifest)
	if err != nil {
		logger.Error("inspect --holdout-manifest failed", "err", err)
		return forward.ManifestMeta{}, nil, 1
	}
	logQuarantinedManifest(logger, "--holdout-manifest", hm)
	return devMeta, &hm, 0
}

func resolveHoldoutWindowArgs(cf courtFlags, holdMeta *forward.ManifestMeta, logger *slog.Logger) (string, string, bool) {
	if holdMeta == nil {
		return "", "", true
	}
	hs, he := strings.TrimSpace(cf.holdoutStart), strings.TrimSpace(cf.holdoutEnd)
	if (hs != "" && hs != holdMeta.HoldoutStart) || (he != "" && he != holdMeta.HoldoutEnd) {
		logger.Error("--holdout-start/--holdout-end mismatch with --holdout-manifest")
		return "", "", false
	}
	if hs == "" {
		hs = holdMeta.HoldoutStart
	}
	if he == "" {
		he = holdMeta.HoldoutEnd
	}
	return hs, he, true
}

func isValidSHA256Hex(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < 64; i++ {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func resolveCourtPreregHash(cf courtFlags, logger *slog.Logger) (string, int) {
	want := strings.ToLower(strings.TrimSpace(cf.preregSHA256))
	if strings.TrimSpace(cf.preregPath) == "" {
		if want == "" {
			return "", 0
		}
		if !isValidSHA256Hex(want) {
			logger.Error("invalid --prereg-sha256: expected 64-char hex digest", "prereg_sha256", cf.preregSHA256)
			return "", 2
		}
		return want, 0
	}
	sum, err := forward.SHA256File(cf.preregPath)
	if err != nil {
		logger.Error("hash --prereg failed", "err", err)
		return "", 1
	}
	if want != "" && want != sum {
		logger.Error("--prereg-sha256 does not match --prereg", "want", want, "got", sum)
		return "", 2
	}
	return sum, 0
}

func loadCourtRegistry(specDir string, explicit bool) (*spec.Registry, error) {
	if explicit {
		return spec.LoadRegistry(strings.TrimSpace(specDir))
	}
	resolved := resolveCourtSpecDir(specDir, false)
	if st, err := os.Stat(resolved); err == nil && st.IsDir() {
		return spec.LoadRegistry(resolved)
	}
	fsys, err := parangsae.EmbeddedMarketsFS()
	if err != nil {
		return nil, err
	}
	return spec.LoadRegistryFS(fsys)
}
