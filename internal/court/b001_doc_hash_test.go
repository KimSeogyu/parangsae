package court

import (
	"crypto/sha256"
	"encoding/hex"
	"testing"

	"parangsae/internal/event"
	"parangsae/internal/event/buyback"
	"parangsae/internal/event/mezzanine"
)

func payloadDigest(payload any) string {
	h := sha256.New()
	hashFactPayload(h, payload)
	return hex.EncodeToString(h.Sum(nil))
}

func TestStreamHashCoversParsedB001Fields(t *testing.T) {
	cases := []struct {
		name         string
		base, change any
	}{
		{"buyback_other_class_shares", buyback.Doc{RceptNo: "20241216000362"}, buyback.Doc{RceptNo: "20241216000362", OtherShares: 829_012}},
		{"buyback_market_sale", buyback.Doc{Disposal: buyback.DisposalShares{Block: 1}}, buyback.Doc{Disposal: buyback.DisposalShares{Block: 1, Market: 1}}},
		{"buyback_block_trade", buyback.Doc{Disposal: buyback.DisposalShares{Market: 1}}, buyback.Doc{Disposal: buyback.DisposalShares{Block: 1}}},
		{"buyback_off_market", buyback.Doc{Disposal: buyback.DisposalShares{Block: 1}}, buyback.Doc{Disposal: buyback.DisposalShares{OffMarket: 1}}},
		{"buyback_other_method", buyback.Doc{Disposal: buyback.DisposalShares{OffMarket: 1}}, buyback.Doc{Disposal: buyback.DisposalShares{Other: 1}}},
		{"mezzanine_floor_price", mezzanine.Doc{RceptNo: "20241231000001"}, mezzanine.Doc{RceptNo: "20241231000001", FloorPrice: 1_041}},
		{"unread_fields", event.ParsedDisclosure{RceptNo: "20241231000001"}, event.ParsedDisclosure{RceptNo: "20241231000001", Unread: "principal"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if payloadDigest(tc.base) == payloadDigest(tc.change) {
				t.Fatal("changing the field must change the canonical stream hash")
			}
		})
	}
}
