package buyback

import (
	"strings"

	"parangsae/internal/event"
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

	outsideTransferCues = []string{"교환사채", "제3자", "상호지분"}
	employeeCues        = []string{
		"임원", "직원", "종업원", "퇴직자", "우리사주", "근로복지기금",
		"주식매수선택권", "스톡옵션", "스톡그랜트", "상여", "성과급", "성과보상", "RSU",
	}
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

func containsAny(text string, cues []string) bool {
	compact := event.StripInlineSpaces(text)
	for _, cue := range cues {
		if strings.Contains(compact, cue) {
			return true
		}
	}
	return false
}

func movesSharesToOutsider(form string, shares DisposalShares, hasMethodRows bool) bool {
	if !hasMethodRows {
		return event.HasUnnegatedKeyword(form, append([]string{"시간외대량매매"}, outsideTransferCues...))
	}
	if shares.Block > 0 {
		return true
	}
	if shares.OffMarket == 0 && shares.Other == 0 {
		return false
	}
	purpose := disposalPurpose(form)
	return event.HasUnnegatedKeyword(purpose, outsideTransferCues) || !containsAny(purpose, employeeCues)
}
