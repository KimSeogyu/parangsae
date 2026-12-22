package opendart

import "testing"

func TestMaySucceedComparesCorpFamilyFilerAndOrder(t *testing.T) {
	offer := ListItem{CorpCode: "00126380", StockCode: "005930", FlrNm: "(주)갑홀딩스", ReportNm: "공개매수신고서", RceptNo: "20261116000021"}
	rights := ListItem{CorpCode: "00126380", StockCode: "005930", FlrNm: "삼성전자", ReportNm: "주요사항보고서(유상증자결정)", RceptNo: "20261116000021"}
	with := func(item ListItem, reportNm, filer, rceptNo string) ListItem {
		item.ReportNm, item.FlrNm, item.RceptNo = reportNm, filer, rceptNo
		return item
	}
	otherCorp := with(offer, "[기재정정]공개매수신고서", "갑홀딩스", "20261116000022")
	otherCorp.CorpCode = "00999999"
	for _, tc := range []struct {
		name           string
		later, earlier ListItem
		want           bool
	}{
		{"amendment_of_the_same_filer", with(offer, "[기재정정]공개매수신고서", "갑홀딩스 주식회사", "20261116000022"), offer, true},
		{"joint_filing_led_by_the_same_filer", with(offer, "공개매수철회신고서", "갑홀딩스 외 1명", "20261116000022"), offer, true},
		{"filer_not_stated", with(offer, "공개매수철회신고서", "", "20261116000022"), offer, true},
		{"rival_filer", with(offer, "공개매수철회신고서", "을파트너스", "20261116000022"), offer, false},
		{"filed_earlier", with(offer, "[기재정정]공개매수신고서", "갑홀딩스", "20261116000020"), offer, false},
		{"same_filing", offer, offer, false},
		{"other_company", otherCorp, offer, false},
		{"other_family", with(rights, "[기재정정]주요사항보고서(유상증자결정)", "갑홀딩스", "20261116000022"), offer, false},
		{"rights_filer_name_differs", with(rights, "[기재정정]주요사항보고서(유상증자결정)", "삼성전자 대리인", "20261116000022"), rights, true},
	} {
		if got := MaySucceed(tc.later, tc.earlier); got != tc.want {
			t.Errorf("%s: MaySucceed = %v, want %v", tc.name, got, tc.want)
		}
	}
}
