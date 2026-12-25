package court

import (
	"fmt"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type holdoutPrecheckInput struct {
	req      TrialRequest
	devMeta  forward.ManifestMeta
	holdMeta forward.ManifestMeta
	existing forward.TrialLog
	hyp      string
	prereg   string
}

func prevalidateHoldoutManifests(in holdoutPrecheckInput) error {
	if in.req.AssetClass == spec.AssetUSEquity {
		return ErrUSEquityHoldoutForbidden
	}
	if err := checkHoldoutMetaWindow(in.req, in.devMeta, in.holdMeta); err != nil {
		return err
	}
	if err := checkDisjointDisclosures(in.devMeta, in.holdMeta); err != nil {
		return err
	}
	if err := checkHoldoutMarkets(in.req, in.devMeta, in.holdMeta); err != nil {
		return err
	}
	if in.req.ValidateManifest != nil {
		if err := in.req.ValidateManifest(in.holdMeta); err != nil {
			return err
		}
	}
	if !in.req.UnlockHoldout {
		return nil
	}
	if isHoldoutAlreadyUnlocked(in.existing, holdoutUnlockQuery{
		hyp:                in.hyp,
		prereg:             in.prereg,
		holdoutManifestSHA: in.holdMeta.ManifestSHA256,
		assetClass:         in.req.AssetClass,
		holdoutStart:       in.req.HoldoutStart,
		holdoutEnd:         in.req.HoldoutEnd,
	}) {
		return forward.ErrHoldoutAlreadyUsed
	}
	return verifySignerInKeyring(in.req.ReceiptSigner, in.req.ReceiptKeyring)
}

func checkHoldoutMetaWindow(req TrialRequest, devMeta, holdMeta forward.ManifestMeta) error {
	if holdMeta.Split != "holdout" {
		return fmt.Errorf("%w: holdout manifest split=%q, want holdout", ErrInvalidManifest, holdMeta.Split)
	}
	if holdMeta.AssetClass != req.AssetClass {
		return fmt.Errorf("%w: holdout manifest asset_class=%q, want %q", ErrInvalidManifest, holdMeta.AssetClass, req.AssetClass)
	}
	if devMeta.BarInterval != "" && holdMeta.BarInterval != devMeta.BarInterval {
		return fmt.Errorf("%w: holdout bar_interval=%q != dev %q", ErrInvalidManifest, holdMeta.BarInterval, devMeta.BarInterval)
	}
	start, end := req.HoldoutStart, req.HoldoutEnd
	if !req.UnlockHoldout && start == "" && end == "" {
		start, end = holdMeta.HoldoutStart, holdMeta.HoldoutEnd
	}
	if holdMeta.HoldoutStart != start || holdMeta.HoldoutEnd != end {
		return fmt.Errorf("%w: holdout window (%s..%s) != manifest (%s..%s)",
			ErrMissingHoldoutWindow, start, end, holdMeta.HoldoutStart, holdMeta.HoldoutEnd)
	}
	lower, upper, err := holdoutWindowBounds(req.AssetClass, start, end)
	if err != nil {
		return err
	}
	if holdMeta.MinAvailUs <= 0 || holdMeta.MinAvailUs < lower || holdMeta.MaxAvailUs >= upper {
		return fmt.Errorf("%w: holdout manifest timestamps [%d, %d] outside [%d, %d)",
			ErrInvalidManifest, holdMeta.MinAvailUs, holdMeta.MaxAvailUs, lower, upper)
	}
	if len(holdMeta.TradableInstrumentKeys) == 0 {
		return fmt.Errorf("%w: holdout manifest has 0 tradable instruments", ErrInvalidManifest)
	}
	return nil
}

func checkDisjointDisclosures(devMeta, holdMeta forward.ManifestMeta) error {
	if len(devMeta.DisclosureRceptNos) == 0 || len(holdMeta.DisclosureRceptNos) == 0 {
		return nil
	}
	devSet := make(map[string]bool, len(devMeta.DisclosureRceptNos))
	for _, r := range devMeta.DisclosureRceptNos {
		if t := strings.TrimSpace(r); t != "" {
			devSet[t] = true
		}
	}
	for _, r := range holdMeta.DisclosureRceptNos {
		if t := strings.TrimSpace(r); t != "" && devSet[t] {
			return fmt.Errorf("%w: overlapping disclosure rcept_no %s between dev and holdout", ErrInvalidManifest, t)
		}
	}
	return nil
}

type holdoutGuardIterator struct {
	inner     forward.FactIterator
	lowerUs   int64
	upperUs   int64
	devRcepts map[string]bool
	err       error
}

type holdoutGuardSpec struct {
	ac        spec.AssetClass
	start     string
	end       string
	devRcepts []string
}

func newHoldoutGuardIterator(inner forward.FactIterator, spec holdoutGuardSpec) (*holdoutGuardIterator, error) {
	lower, upper, err := holdoutWindowBounds(spec.ac, spec.start, spec.end)
	if err != nil {
		return nil, err
	}
	seen := make(map[string]bool, len(spec.devRcepts))
	for _, r := range spec.devRcepts {
		if t := strings.TrimSpace(r); t != "" {
			seen[t] = true
		}
	}
	return &holdoutGuardIterator{inner: inner, lowerUs: lower, upperUs: upper, devRcepts: seen}, nil
}

func (g *holdoutGuardIterator) Next() (timeline.Fact, bool) {
	if g.err != nil || g.inner == nil {
		return timeline.Fact{}, false
	}
	f, ok := g.inner.Next()
	if !ok {
		return timeline.Fact{}, false
	}
	if f.TS.SourceAvailable < g.lowerUs || f.TS.SourceAvailable >= g.upperUs {
		g.err = fmt.Errorf("%w: holdout fact ts=%d outside [%d, %d)", ErrInvalidManifest, f.TS.SourceAvailable, g.lowerUs, g.upperUs)
		return timeline.Fact{}, false
	}
	if f.Kind == timeline.FactDisclosure {
		if meta, ok := f.DisclosureMeta(); ok {
			if g.devRcepts[meta.RceptNo] || (meta.Supersedes != "" && g.devRcepts[meta.Supersedes]) {
				g.err = fmt.Errorf("%w: holdout disclosure %s overlaps dev window", ErrInvalidManifest, meta.RceptNo)
				return timeline.Fact{}, false
			}
		}
	}
	return f, true
}

func (g *holdoutGuardIterator) Err() error {
	if g.err != nil {
		return g.err
	}
	if g.inner == nil {
		return nil
	}
	return g.inner.Err()
}

func (g *holdoutGuardIterator) Close() error {
	if g.inner == nil {
		return nil
	}
	return g.inner.Close()
}
