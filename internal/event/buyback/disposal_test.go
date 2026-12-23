package buyback

import (
	"fmt"
	"strings"
	"testing"
)

func disposalFormText(purpose string, m DisposalShares, counterparties []string) string {
	cell := func(v int64) string {
		if v == 0 {
			return "-"
		}
		return fmt.Sprint(v)
	}
	text := buybackCover + "자기주식 처분 결정\n1. 처분예정주식(주) | 보통주식 | " + cell(m.Market+m.Block+m.OffMarket+m.Other) +
		"\n기타주식 | -\n3. 처분예정금액(원) | 보통주식 | 1,000,000\n기타주식 | -\n5. 처분목적 | " + purpose +
		"\n6. 처분방법 | 시장을 통한 매도(주) | " + cell(m.Market) + "\n시간외대량매매(주) | " + cell(m.Block) +
		"\n장외처분(주) | " + cell(m.OffMarket) + "\n기 타(주) | " + cell(m.Other) + "\n7. 위탁투자중개업자 | -\n" +
		"11. 기타 투자판단에 참고할 사항\n시간외대량매매\n에 의한 처분으로 해당사항이 없습니다.\n" +
		"【자기주식 처분 결정 전 자기주식 보유현황】\n취득방법 | 주식의 종류 | 기초수량 | 변동 수량 | 기말수량 | 비고\n총 계(a+b+c) | 보통주식 | 1,241,570 | - | 1,241,570 | -\n"
	if len(counterparties) == 0 {
		return text
	}
	return text + "【처분 대상자별 회사 및 최대주주와의 관계, 선정경위 등】\n처분대상자 | 회사 또는 최대주주와의 관계 | 선정경위 | 처분주식수(주) | 비고\n" + strings.Join(counterparties, "\n") + "\n"
}

func requireDisposal(t *testing.T, rceptNo, text string, methods DisposalShares, toOutsider bool) {
	t.Helper()
	for layout, plain := range map[string]string{"rows": text, "one_cell_per_line": strings.ReplaceAll(text, " | ", "\n")} {
		_, d := parseBuyback(t, rceptNo, "주요사항보고서(자기주식처분결정)", plain)
		if d.Disposal != methods || d.IsThirdPartyOrEB != toOutsider {
			t.Fatalf("%s: disposal=%+v third_party=%v, want %+v %v", layout, d.Disposal, d.IsThirdPartyOrEB, methods, toOutsider)
		}
	}
}

func TestBuybackDisposalCounterpartyFromFilings(t *testing.T) {
	cases := []struct {
		rceptNo, purpose string
		methods          DisposalShares
		counterparties   []string
		toOutsider       bool
	}{
		{"20241216000157", "퇴직자 인센티브 자사주 지급", DisposalShares{0, 0, 0, 1_401}, nil, false},
		{"20241216000161", "타법인 주식 취득 대금 중일부를 자기주식으로 지급", DisposalShares{0, 0, 1_224_157, 0}, []string{"(주)피앤씨 | 거래처 | 회사의 경영상 사업경쟁력 강화를 위한적합성을 고려하여 이사회에서 선정 | 1,224,157 | -"}, true},
		{"20241216000283", "자기주식을 교환대상으로 하는 교환사채 발행", DisposalShares{0, 0, 0, 130_000}, nil, true},
		{"20241217000301", "주식매수선택권 행사에 따른 자기주식 교부", DisposalShares{0, 0, 0, 37_898}, nil, false},
		{"20241217000389", "신규 Business 협력을 위한 전략적 제휴", DisposalShares{0, 0, 237_769, 0}, []string{"(주)이루온 | 없음 | 향후 전략적 사업제휴 등을 고려하여 산정 | 237,769 | -"}, true},
		{"20241217000414", "신규 Business 협력을 위한 전략적제휴", DisposalShares{0, 0, 838_942, 0}, []string{"유엔젤(주) | 없음 | 신규 Business 협력을 위한 전략적 제휴 목적을고려하여 선정 | 838,942 | -"}, true},
		{"20241218000196", "임직원 대상 성과보상 및 자사주 보유 독려", DisposalShares{0, 0, 0, 207_783}, nil, false},
		{"20241218000253", "자기주식을 교환대상으로 하는 교환사채 발행", DisposalShares{0, 0, 0, 780_538}, []string{"주식회사 티에스인베스트먼트(*1) | - | 투자자의 납입능력 및 시기 등을 고려 | 325,224 | -", "JB우리캐피탈 주식회사 | - | 투자자의 납입능력 및 시기 등을 고려 | 130,089 | -", "케이비 디지털 플랫폼 펀드 | - | 투자자의 납입능력 및 시기 등을 고려 | 325,224 | -", "(*1) 상기 인수인은 업무집행조합원으로 2025년 1월 13일까지 교환사채권을 인수할 투자조합이 확정될 예정입니다."}, true},
		{"20241218000328", "주식매수청구권 행사로 취득한 자기주식의 기한 내 처분(자본시장법 제165조의5)", DisposalShares{6_211, 0, 0, 0}, nil, false},
		{"20241219000350", "유엔젤사내근로복지기금 출연", DisposalShares{0, 0, 170_000, 0}, []string{"유엔젤사내근로복지기금 | 기타 | 유엔젤사내근로복지기금 출연 | 170,000 | -"}, false},
		{"20241219000379", "운영자금 확보 및 차입금 상환", DisposalShares{0, 229_298, 0, 0}, []string{"LS전선(주) | 계열회사 | 운영자금 확보 및 차입금 상환 | 229,298 | -"}, true},
		{"20241219000516", "임직원 주식 교부", DisposalShares{0, 0, 2_114, 0}, nil, false},
		{"20241220000153", "종업원에 대한 상여금 지급", DisposalShares{0, 0, 0, 2_930}, nil, false},
		{"20241220000155", "임원 상여금 지급", DisposalShares{0, 0, 0, 49_518}, nil, false},
		{"20241220000193", "임직원에 대한 성과금으로 자기주식을 지급", DisposalShares{0, 0, 0, 240_454}, nil, false},
		{"20241220000389", "임직원의 장기근속 포상에 따른 자기주식 지급", DisposalShares{0, 0, 0, 7_226}, nil, false},
		{"20241220000427", "종업원에 대한 상여금 지급 (종업원 RSU 지급)", DisposalShares{0, 0, 0, 17_362}, nil, false},
		{"20241223000345", "임직원에 대한 성과급 지급", DisposalShares{0, 0, 16_595, 0}, nil, false},
		{"20241223000385", "임직원 성과급 지급", DisposalShares{0, 0, 44_814, 0}, nil, false},
		{"20241224000200", "임직원에 대한 성과상여금 지급", DisposalShares{0, 0, 0, 65_100}, nil, false},
		{"20241224000455", "임직원에 대한 상여금 지급", DisposalShares{0, 0, 0, 11_660}, nil, false},
		{"20241224000511", "신사업 및 연구개발 투자재원 확보", DisposalShares{0, 324_480, 0, 0}, []string{"(주)드림디엔에스 | 계열회사 | 투자 의향 및 경영상 목적 달성 부합 | 324,480 | -"}, true},
		{"20241226000299", "임직원 상여지급을 위한 우리사주조합 무상 출연", DisposalShares{0, 0, 0, 72_905}, nil, false},
		{"20241226000373", "자기주식을 교환대상으로 하는 교환사채 발행", DisposalShares{0, 0, 0, 409_836}, nil, true},
		{"20241226000376", "기업운영자금 확보 및 재무구조 개선", DisposalShares{0, 85_000, 0, 0}, nil, true},
		{"20241226000388", "타법인 주식 취득에 따른 인수대금중 일부를 자기주식으로 지급", DisposalShares{0, 0, 0, 118_149}, nil, true},
		{"20241226000562", "자기자본 증가를 통한 재무구조 개선", DisposalShares{0, 319_716, 0, 0}, []string{"(주)네패스이앤씨 | 최대주주의 특수관계인 | 이사회 결의를 통한 선정 | 319,716 | 관계회사"}, true},
		{"20241227000203", "자기자본 증가를 통한 재무구조 개선", DisposalShares{0, 0, 319_716, 0}, []string{"(주)네패스이앤씨 | 최대주주의 특수관계인 | 이사회 결의를 통한 선정 | 319,716 | 관계회사"}, true},
		{"20241230000201", "퇴직자 인센티브 자사주 지급", DisposalShares{0, 0, 0, 5_499}, nil, false},
		{"20241230000279", "- 자기주식 유동화를 통한 주식거래량 활성화- 기관투자자 우호자금 유치", DisposalShares{0, 0, 0, 0}, []string{"신한투자증권 주식회사 | - | 투자자의 납입능력 및 시기 등을 고려 | 729,927 | -", "(본건 펀드 1의 신탁업자 지위에서) KB증권 주식회사 | - | 투자자의 납입능력 및 시기 등을 고려 | 729,927 | -", "주1) | 처분대상자별 처분주식수는 교환사채 인수금액을 처분금액으로 산술평균하여 계산한 후 단주는 절사하였습니다."}, false},
	}
	for _, tc := range cases {
		t.Run(tc.rceptNo, func(t *testing.T) {
			requireDisposal(t, tc.rceptNo, disposalFormText(tc.purpose, tc.methods, tc.counterparties), tc.methods, tc.toOutsider)
		})
	}
}

func TestDisposalWithoutCounterpartyTableNeedsAnOutsideDeal(t *testing.T) {
	cases := map[string]bool{
		"사내복지기금 출연":                   false,
		"구성원 주주참여 프로그램 운영":            false,
		"장기인센티브(LTI) 지급":              false,
		"주식기준보상 지급":                   false,
		"이사 보수 지급":                    false,
		"교환사채 발행 없이 임직원 상여 지급":        false,
		"자기주식을 교환대상으로 하는 교환사채 발행":     true,
		"제3자 매각":                      true,
		"상호지분 취득을 통한 협력 강화":           true,
		"타법인 주식 양수 대금의 일부를 자기주식으로 지급": true,
	}
	for purpose, toOutsider := range cases {
		for _, methods := range []DisposalShares{{OffMarket: 12_000}, {Other: 12_000}} {
			t.Run(purpose, func(t *testing.T) {
				requireDisposal(t, "20240308000001", disposalFormText(purpose, methods, nil), methods, toOutsider)
			})
		}
	}
}

func TestDisposalCounterpartyTableIsFoundBehindANoteThatNamesIt(t *testing.T) {
	methods := DisposalShares{OffMarket: 237_769}
	text := disposalFormText("재무구조 개선", methods, []string{"(주)이루온 | 없음 | 향후 전략적 사업제휴 등을 고려하여 산정 | 237,769 | -"})
	const notes = "11. 기타 투자판단에 참고할 사항\n"
	text = strings.Replace(text, notes, notes+"- 처분 대상자별 세부 내역은 하단의 표를 참고하시기 바랍니다.\n", 1)
	requireDisposal(t, "20241217000389", text, methods, true)
}

func TestDisposalCounterpartyTableOverridesThePurpose(t *testing.T) {
	cases := []struct {
		name, purpose  string
		counterparties []string
		toOutsider     bool
	}{
		{"investor_under_an_employee_like_purpose", "임직원 보상 재원 마련", []string{"한국교직원공제회 | - | 납입능력을 고려 | 12,000 | -"}, true},
		{"employees_and_an_investor", "주식기준보상 지급", []string{"당사 임직원 35명 | 임직원 | 성과 보상 | 2,000 | -", "(주)이루온 | 없음 | 전략적 제휴 | 10,000 | -"}, true},
		{"company_run_by_an_officer", "주식기준보상 지급", []string{"(주)이루온 | 임원이 최대주주인 회사 | 전략적 제휴 | 12,000 | -"}, true},
		{"construction_workers_mutual_aid_fund", "임직원 보상 재원 마련", []string{"건설근로자공제회 | - | 납입능력을 고려 | 12,000 | -"}, true},
		{"largest_shareholder_who_is_also_chief_executive", "주식기준보상 지급", []string{"홍길동 | 최대주주 및 대표이사 | 경영권 안정 | 12,000 | -"}, true},
		{"chief_executive", "주식기준보상 지급", []string{"홍길동 | 대표이사 | 성과 보상 | 12,000 | -"}, false},
		{"affiliate_officer", "주식기준보상 지급", []string{"홍길동 | 계열회사 임원(미등기) | 성과 보상 | 12,000 | -"}, false},
		{"employees_only", "제3자배정 대상 임직원 상여 지급", []string{"당사 임직원 35명 | - | 성과 보상 | 12,000 | -", "합 계 | - | - | 12,000 | -"}, false},
		{"named_officer", "주식기준보상 지급", []string{"홍길동 | 미등기임원 | 성과 보상 | 12,000 | -"}, false},
		{"employee_stock_ownership_association", "무상 출연", []string{"우리사주조합 | 기타 | 무상 출연 | 12,000 | -"}, false},
		{"table_left_empty", "주식기준보상 지급", []string{"- | - | - | - | -"}, false},
		{"table_left_empty_for_an_exchangeable_bond", "교환사채 발행", []string{"- | - | - | - | -"}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			methods := DisposalShares{Other: 12_000}
			requireDisposal(t, "20240308000001", disposalFormText(tc.purpose, methods, tc.counterparties), methods, tc.toOutsider)
		})
	}
}
