package buyback

import (
	"slices"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/event"
)

type DisposalShares struct {
	Market    int64
	Block     int64
	OffMarket int64
	Other     int64
}

var (
	disposalPurposeLabel   = event.NewFormLabel("처분목적")
	disposalMarketLabel    = event.NewFormLabel("시장을 통한 매도")
	disposalBlockLabel     = event.NewFormLabel("시간외대량매매")
	disposalOffMarketLabel = event.NewFormLabel("장외처분")
	disposalOtherLabel     = event.NewFormLabel("기타(주)")

	outsideTransferCues = []string{"교환사채", "제3자", "상호지분", "타법인주식"}
)

func readDisposalShares(form string) (DisposalShares, bool) {
	market, _ := disposalMarketLabel.ReadShares(form)
	block, _ := disposalBlockLabel.ReadShares(form)
	offMarket, _ := disposalOffMarketLabel.ReadShares(form)
	other, _ := disposalOtherLabel.ReadShares(form)
	shares := DisposalShares{Market: market.Value, Block: block.Value, OffMarket: offMarket.Value, Other: other.Value}
	return shares, market.Read || block.Read || offMarket.Read || other.Read
}

func disposalPurpose(form string) string {
	tail, ok := disposalPurposeLabel.Tail(form)
	if !ok {
		return ""
	}
	purpose, _, _ := strings.Cut(strings.TrimLeft(tail, " \t\n|:"), "\n")
	return purpose
}

func movesSharesToOutsider(plainText, form string, shares DisposalShares, hasMethodRows bool) bool {
	if !hasMethodRows {
		return event.HasUnnegatedKeyword(form, append([]string{"시간외대량매매"}, outsideTransferCues...))
	}
	if shares.Block > 0 {
		return true
	}
	if shares.OffMarket == 0 && shares.Other == 0 {
		return false
	}
	if parties := disposalCounterparties(event.RestatedBody(plainText)); len(parties) > 0 {
		return slices.ContainsFunc(parties, counterparty.isOutsider)
	}
	return event.HasUnnegatedKeyword(disposalPurpose(form), outsideTransferCues)
}
