package spec

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/fixed"
)

type MarginContext struct {
	Realm          Realm
	Venue          VenueSpec
	Listing        ListingSpec
	MarginMode     MarginMode
	AccountEquity  fixed.Int128
	CrossEquity    fixed.Int128
	PositionQty    fixed.Int128
	OrderDeltaQty  fixed.Int128
	MarkPrice      fixed.Int128
	IsolatedLocked fixed.Int128
	BorrowPayable  fixed.Int128
	ShortLiability fixed.Int128
}

type PreTradeContext struct {
	Realm                       Realm
	Instrument                  InstrumentSpec
	Venue                       VenueSpec
	Listing                     ListingSpec
	AvailUs                     int64
	Side                        Side
	ReduceOnly                  bool
	OrderQty                    fixed.Int128
	MarkPrice                   fixed.Int128
	IndexPrice                  fixed.Int128
	UnderlyingRefClose          fixed.Int128
	AccountEquity               fixed.Int128
	CurrentPositionQty          fixed.Int128
	OtherPositionsGrossNotional fixed.Int128
}

type PositionRiskContext struct {
	Realm                       Realm
	Instrument                  InstrumentSpec
	Venue                       VenueSpec
	Listing                     ListingSpec
	AvailUs                     int64
	MarkPrice                   fixed.Int128
	IndexPrice                  fixed.Int128
	UnderlyingRefClose          fixed.Int128
	AccountEquity               fixed.Int128
	CurrentPositionQty          fixed.Int128
	OtherPositionsGrossNotional fixed.Int128
}

type MarginRule interface {
	InitialMargin(ctx MarginContext) (fixed.Int128, error)
	MaintenanceMargin(ctx MarginContext) (fixed.Int128, error)
}

type PreTradeRiskRule interface {
	CheckEntry(ctx PreTradeContext) error
}

type PositionRiskRule interface {
	MaxPositionAbsQty(ctx PositionRiskContext) (*fixed.Int128, error)
}

type AssetSpecProvider interface {
	MarginRules() map[VenueID]MarginRule
	PreTradeRiskRules() []PreTradeRiskRule
	PositionRiskRules() []PositionRiskRule
	ValidateRunConfig(barInterval string, fillDelayBars int) error
	AssetSpecCodeSHA256() string
}

type AssetSpecPackageContributor interface {
	AssetSpecCodeEntries() map[string]string
}

type combinedAssetSpecProvider struct {
	marginRules  map[VenueID]MarginRule
	preTrade     []PreTradeRiskRule
	positionRisk []PositionRiskRule
	validators   []func(string, int) error
	codeSHA256   string
}

type codeHashAcc struct {
	entries   map[string]string
	rawHashes []string
	rawIdx    []int
}

func CombineAssetSpecProviders(providers ...AssetSpecProvider) (AssetSpecProvider, error) {
	out := &combinedAssetSpecProvider{
		marginRules: make(map[VenueID]MarginRule),
	}
	acc := &codeHashAcc{
		entries: make(map[string]string),
	}
	for idx, p := range providers {
		if p == nil {
			continue
		}
		if err := mergeMarginRules(out.marginRules, p.MarginRules()); err != nil {
			return nil, err
		}
		out.preTrade = append(out.preTrade, p.PreTradeRiskRules()...)
		out.positionRisk = append(out.positionRisk, p.PositionRiskRules()...)
		out.validators = append(out.validators, p.ValidateRunConfig)
		if err := collectProviderCodeHash(idx, p, acc); err != nil {
			return nil, err
		}
	}
	out.codeSHA256 = finalizeCombinedCodeHash(acc)
	return out, nil
}

func mergeMarginRules(dst, src map[VenueID]MarginRule) error {
	for venue, rule := range src {
		if _, dup := dst[venue]; dup {
			return fmt.Errorf("spec: duplicate margin rule for venue %s", venue)
		}
		dst[venue] = rule
	}
	return nil
}

func collectProviderCodeHash(idx int, p AssetSpecProvider, acc *codeHashAcc) error {
	if c, ok := p.(AssetSpecPackageContributor); ok {
		for pkg, hash := range c.AssetSpecCodeEntries() {
			if prev, exists := acc.entries[pkg]; exists && prev != hash {
				return fmt.Errorf("spec: conflicting asset spec code hash for %s", pkg)
			}
			acc.entries[pkg] = hash
		}
		return nil
	}
	if h := p.AssetSpecCodeSHA256(); h != "" {
		acc.rawHashes = append(acc.rawHashes, h)
		acc.rawIdx = append(acc.rawIdx, idx)
	}
	return nil
}

func finalizeCombinedCodeHash(acc *codeHashAcc) string {
	if len(acc.entries) == 0 {
		if len(acc.rawHashes) == 0 {
			return ""
		}
		if len(acc.rawHashes) == 1 {
			return acc.rawHashes[0]
		}
	}
	merged := maps.Clone(acc.entries)
	for i, h := range acc.rawHashes {
		merged[fmt.Sprintf("provider:%d", acc.rawIdx[i])] = h
	}
	keys := make([]string, 0, len(merged))
	for k := range merged {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var sb strings.Builder
	for _, k := range keys {
		sb.WriteString(k)
		sb.WriteByte(' ')
		sb.WriteString(merged[k])
		sb.WriteByte('\n')
	}
	sum := sha256.Sum256([]byte(sb.String()))
	return hex.EncodeToString(sum[:])
}

func (c *combinedAssetSpecProvider) MarginRules() map[VenueID]MarginRule {
	return maps.Clone(c.marginRules)
}

func (c *combinedAssetSpecProvider) PreTradeRiskRules() []PreTradeRiskRule {
	return slices.Clone(c.preTrade)
}

func (c *combinedAssetSpecProvider) PositionRiskRules() []PositionRiskRule {
	return slices.Clone(c.positionRisk)
}

func (c *combinedAssetSpecProvider) ValidateRunConfig(barInterval string, fillDelayBars int) error {
	for _, fn := range c.validators {
		if err := fn(barInterval, fillDelayBars); err != nil {
			return err
		}
	}
	return nil
}

func (c *combinedAssetSpecProvider) AssetSpecCodeSHA256() string {
	return c.codeSHA256
}
