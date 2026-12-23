package court

import (
	"testing"

	"github.com/KimSeogyu/parangsae/internal/event"
	"github.com/KimSeogyu/parangsae/internal/event/buyback"
	"github.com/KimSeogyu/parangsae/internal/event/mezzanine"
)

func payloadDigest(payload any) string {
	h := newStreamHasher()
	hashFactPayload(h, payload)
	return h.digest()
}

func TestFutureMutationChangesParsedB001Fields(t *testing.T) {
	bb := buyback.Doc{OtherShares: 829_012, Disposal: buyback.DisposalShares{Market: 1, Block: 2, OffMarket: 3, Other: 4}}
	mutated := mutateBuybackDoc(bb)
	if mutated.OtherShares == bb.OtherShares || mutated.Disposal.Market == bb.Disposal.Market || mutated.Disposal.Block == bb.Disposal.Block ||
		mutated.Disposal.OffMarket == bb.Disposal.OffMarket || mutated.Disposal.Other == bb.Disposal.Other {
		t.Fatalf("P1 must mutate every disposal field a strategy could read: %+v", mutated)
	}
	bond := mezzanine.Doc{FloorPrice: 1_041}
	if mutateMezzanineDoc(bond).FloorPrice == bond.FloorPrice {
		t.Fatal("P1 must mutate the floor price")
	}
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
