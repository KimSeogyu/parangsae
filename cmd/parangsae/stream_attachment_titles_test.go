package main

import (
	"testing"

	"github.com/KimSeogyu/parangsae/internal/event"
)

func attachmentTitleByFamily() map[event.Family]string {
	return map[event.Family]string{
		event.FamilyTender:     "공개매수신고서",
		event.FamilyRights:     "주요사항보고서(유상증자결정)",
		event.FamilyBuyback:    "주요사항보고서(자기주식취득결정)",
		event.FamilyContract:   "단일판매ㆍ공급계약체결",
		event.FamilyOwnership:  "주식등의대량보유상황보고서",
		event.FamilyMezzanine:  "주요사항보고서(전환사채권발행결정)",
		event.FamilyGovernance: "현금ㆍ현물배당결정",
	}
}

func TestEveryParserRejectsAttachmentOnlyAmendmentTitles(t *testing.T) {
	t.Parallel()
	titles := attachmentTitleByFamily()
	if len(titles) != len(streamDisclosureParsers) {
		t.Fatalf("title table covers %d families, parsers cover %d", len(titles), len(streamDisclosureParsers))
	}
	for _, p := range streamDisclosureParsers {
		title := titles[p.Family()]
		if !p.Matches(title) || !p.Matches("[기재정정]"+title) {
			t.Fatalf("%s parser must match %q and its content amendment", p.Family(), title)
		}
		if p.Matches("[첨부정정]" + title) {
			t.Fatalf("%s parser must reject the attachment-only amendment [첨부정정]%s", p.Family(), title)
		}
	}
	if fam, ok := matchEventDisclosureFamily("[첨부정정]주요사항보고서(전환사채권발행결정)"); ok {
		t.Fatalf("collect must not route an attachment-only amendment, got family %q", fam)
	}
}

func TestEveryParserKeepsOriginalFilingsRelabeledForAddedAttachments(t *testing.T) {
	t.Parallel()
	titles := attachmentTitleByFamily()
	for _, p := range streamDisclosureParsers {
		title := "[첨부추가]" + titles[p.Family()]
		if !p.Matches(title) {
			t.Fatalf("%s parser must keep %q: DART relabels the only copy of the original filing", p.Family(), title)
		}
	}
}
