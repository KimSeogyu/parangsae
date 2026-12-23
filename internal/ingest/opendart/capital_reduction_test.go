package opendart

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func fetchCapitalReductionActions(t *testing.T, crRows string) ([]CorpActionEvent, error) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/crDecsn.json":
			_, _ = w.Write([]byte(`{"status":"000","message":"정상","list":[` + crRows + `]}`))
		case "/api/fricDecsn.json", "/api/piicDecsn.json", "/api/list.json":
			_, _ = w.Write([]byte(`{"status":"013","message":"조회된 데이타가 없습니다."}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	return New("CAPITAL_REDUCTION_KEY", srv.URL).FetchCorpActions(context.Background(), CorpActionsRequest{
		CorpCode:  "00585608",
		StockCode: "119860",
		FromDate:  timeline.MakeDate(2023, time.January, 1),
		ToDate:    timeline.MakeDate(2024, time.December, 31),
	})
}

func TestFetchCorpActionsTreasuryShareCancellationIsNotAHolderSplit(t *testing.T) {
	for name, row := range map[string]string{
		"method": `{"rcept_no":"20230314000558","bfcr_tisstk_ostk":"48,192,972","atcr_tisstk_ostk":"46,747,183","cr_std":"2023-05-03","cr_mth":"자기주식 소각","cr_rs":"주주가치 제고","bddd":"2023년 03월 14일"}`,
		"reason": `{"rcept_no":"20240715000228","bfcr_tisstk_ostk":"45,301,394","atcr_tisstk_ostk":"39,890,827","cr_std":"2024-08-31","cr_mth":"기타","cr_rs":"보유 자사주 전량 소각을 통한 주주가치 제고","bddd":"2024년 07월 15일"}`,
		"uncompensated cancellation of treasury shares": `{"rcept_no":"20240304000351","bfcr_tisstk_ostk":"8,990,535","atcr_tisstk_ostk":"8,952,495","cr_std":"2024-04-27","cr_mth":"임의 무상소각","cr_rs":"자기주식 소각","bddd":"2024년 03월 04일"}`,
	} {
		evs, err := fetchCapitalReductionActions(t, row)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if len(evs) != 0 {
			t.Fatalf("%s: treasury share cancellation must not change holder share counts, got %+v", name, evs)
		}
	}
}

func TestFetchCorpActionsPaidCapitalReductionFailsClosed(t *testing.T) {
	for name, row := range map[string]string{
		"forced paid cancellation":          `{"rcept_no":"20230919000323","bfcr_tisstk_ostk":"50,200,444","atcr_tisstk_ostk":"43,326,411","cr_std":"2023-10-18","cr_mth":"강제 유상소각","cr_rs":"주주환원","bddd":"2023년 09월 19일"}`,
		"paid reduction reason":             `{"rcept_no":"20230919000323","bfcr_tisstk_ostk":"50,200,444","atcr_tisstk_ostk":"43,326,411","cr_std":"2023-10-18","cr_mth":"주식소각","cr_rs":"유상감자를 통한 투자금 회수","bddd":"2023년 09월 19일"}`,
		"non-uniform reduction":             `{"rcept_no":"20230919000323","bfcr_tisstk_ostk":"50,200,444","atcr_tisstk_ostk":"43,326,411","cr_std":"2023-10-18","cr_mth":"최대주주 보유주식 차등 무상감자","cr_rs":"결손금 보전","bddd":"2023년 09월 19일"}`,
		"unrecognized method":               `{"rcept_no":"20230919000323","bfcr_tisstk_ostk":"50,200,444","atcr_tisstk_ostk":"43,326,411","cr_std":"2023-10-18","cr_mth":"주식소각","cr_rs":"","bddd":"2023년 09월 19일"}`,
		"merge mixed with treasury":         `{"rcept_no":"20230919000323","bfcr_tisstk_ostk":"50,200,444","atcr_tisstk_ostk":"43,326,411","cr_std":"2023-10-18","cr_mth":"주식병합","cr_rs":"재무구조 개선 및 자기주식 소각","bddd":"2023년 09월 19일"}`,
		"spaced paid uniform":               `{"rcept_no":"20230919000323","bfcr_tisstk_ostk":"50,200,444","atcr_tisstk_ostk":"43,326,411","cr_std":"2023-10-18","cr_mth":"유상 균등감자","cr_rs":"주주환원","bddd":"2023년 09월 19일"}`,
		"largest holder only":               `{"rcept_no":"20230919000323","bfcr_tisstk_ostk":"50,200,444","atcr_tisstk_ostk":"43,326,411","cr_std":"2023-10-18","cr_mth":"최대주주 보유주식 무상소각","cr_rs":"결손금 보전","bddd":"2023년 09월 19일"}`,
		"largest holder and related":        `{"rcept_no":"20230919000323","bfcr_tisstk_ostk":"50,200,444","atcr_tisstk_ostk":"43,326,411","cr_std":"2023-10-18","cr_mth":"최대주주 및 특수관계인 보유주식 전량 무상소각","cr_rs":"책임경영","bddd":"2023년 09월 19일"}`,
		"mixed holder treatment":            `{"rcept_no":"20230919000323","bfcr_tisstk_ostk":"50,200,444","atcr_tisstk_ostk":"43,326,411","cr_std":"2023-10-18","cr_mth":"무상감자(최대주주 100% 소각, 일반주주 10:1 병합)","cr_rs":"결손금 보전","bddd":"2023년 09월 19일"}`,
		"cancellation without treasury cue": `{"rcept_no":"20230919000323","bfcr_tisstk_ostk":"50,200,444","atcr_tisstk_ostk":"43,326,411","cr_std":"2023-10-18","cr_mth":"임의 무상소각","cr_rs":"재무구조 개선","bddd":"2023년 09월 19일"}`,
		"blank method with reason":          `{"rcept_no":"20230919000323","bfcr_tisstk_ostk":"50,200,444","atcr_tisstk_ostk":"43,326,411","cr_std":"2023-10-18","cr_mth":"","cr_rs":"결손금 보전","bddd":"2023년 09월 19일"}`,
		"bare uncompensated":                `{"rcept_no":"20230919000323","bfcr_tisstk_ostk":"50,200,444","atcr_tisstk_ostk":"43,326,411","cr_std":"2023-10-18","cr_mth":"무상감자","cr_rs":"결손금 보전","bddd":"2023년 09월 19일"}`,
	} {
		evs, err := fetchCapitalReductionActions(t, row)
		if !errors.Is(err, ErrUnsupportedCapitalReduction) {
			t.Fatalf("%s: expected ErrUnsupportedCapitalReduction, got events=%+v err=%v", name, evs, err)
		}
		if !strings.Contains(err.Error(), "20230919000323") {
			t.Fatalf("%s: error must name the filing, got %v", name, err)
		}
	}
}

func TestFetchCorpActionsProportionalReductionTakesEffectOnRelistingTradingDay(t *testing.T) {
	cases := []struct {
		name string
		row  string
		want string
	}{
		{
			name: "relisting date",
			row:  `{"rcept_no":"20240715000300","bfcr_tisstk_ostk":"10,000,000","atcr_tisstk_ostk":"1,000,000","cr_std":"2024-08-31","crsc_nstklstprd":"2024년 09월 23일","cr_mth":"보통주 10주를 동일한 액면주식 1주로 병합하는 무상감자","cr_rs":"결손금 보전","bddd":"2024년 07월 15일"}`,
			want: "2024-09-23",
		},
		{
			name: "weekend record date without relisting date",
			row:  `{"rcept_no":"20240715000300","bfcr_tisstk_ostk":"10,000,000","atcr_tisstk_ostk":"1,000,000","cr_std":"2024-08-31","crsc_nstklstprd":"-","cr_mth":"무상감자(주식병합)","cr_rs":"결손금 보전","bddd":"2024년 07월 15일"}`,
			want: "2024-09-02",
		},
	}
	for _, tc := range cases {
		evs, err := fetchCapitalReductionActions(t, tc.row)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if len(evs) != 1 || evs[0].Kind != ActionSplit || evs[0].Num != 1_000_000 || evs[0].Den != 10_000_000 || evs[0].EffectiveDate.ISO() != tc.want {
			t.Fatalf("%s: expected 1:10 SPLIT effective %s, got %+v", tc.name, tc.want, evs)
		}
	}
}

func TestFetchCorpActionsPaidReductionWithoutRecordDateFailsClosed(t *testing.T) {
	evs, err := fetchCapitalReductionActions(t, `{"rcept_no":"20230919000323","bfcr_tisstk_ostk":"50,200,444","atcr_tisstk_ostk":"43,326,411","cr_std":"-","cr_mth":"강제 유상소각","cr_rs":"주주환원","bddd":"2023년 09월 19일"}`)
	if !errors.Is(err, ErrUnsupportedCapitalReduction) {
		t.Fatalf("a share-count change from a paid reduction must fail closed even without a record date, got events=%+v err=%v", evs, err)
	}
}

func TestFetchCorpActionsReductionWithoutShareCountChangeDoesNotAbort(t *testing.T) {
	evs, err := fetchCapitalReductionActions(t, `{"rcept_no":"20240715000300","bfcr_tisstk_ostk":"10,000,000","atcr_tisstk_ostk":"10,000,000","cr_std":"2024-08-30","cr_mth":"액면가 감액","cr_rs":"결손금 보전","bddd":"2024년 07월 15일"}`)
	if err != nil {
		t.Fatalf("a reduction that leaves the share count unchanged has no holder event to model: %v", err)
	}
	if len(evs) != 0 {
		t.Fatalf("unchanged share count must not emit a holder event, got %+v", evs)
	}
}

func TestClassifyCapitalReductionMethods(t *testing.T) {
	cases := []struct {
		method, reason string
		want           capitalReductionMethod
	}{
		{"", "", reductionProportional},
		{"", "결손금 보전", reductionUnsupported},
		{"무상감자(주식병합)", "결손금 보전", reductionProportional},
		{"보통주 10주를 동일한 액면주식 1주로 병합", "", reductionProportional},
		{"균등 무상감자", "재무구조 개선", reductionProportional},
		{"무상감자", "결손금 보전", reductionUnsupported},
		{"액면가 감액", "결손금 보전", reductionUnsupported},
		{"유상 균등감자", "", reductionUnsupported},
		{"최대주주 보유주식 무상소각", "", reductionUnsupported},
		{"최대주주 및 특수관계인 보유주식 전량 무상소각", "", reductionUnsupported},
		{"무상감자(최대주주 100% 소각, 일반주주 10:1 병합)", "결손금 보전", reductionUnsupported},
		{"임의 무상소각", "재무구조 개선", reductionUnsupported},
		{"균등 무상감자", "특정 주주 보유분 우선 소각", reductionUnsupported},
		{"자기주식 소각", "주주가치 제고", reductionTreasuryCancellation},
		{"임의 무상소각", "자기주식 소각", reductionTreasuryCancellation},
		{"기타", "자사주 소각", reductionTreasuryCancellation},
		{"주식소각", "", reductionUnsupported},
		{"강제 유상소각", "", reductionUnsupported},
		{"주식병합", "결손 보전 및 자기주식 소각", reductionUnsupported},
		{"최대주주 차등감자", "", reductionUnsupported},
		{"대주주 10주를 1주로, 소액주주 3주를 1주로 병합", "결손금 보전", reductionUnsupported},
		{"소액주주 3주를 1주로 병합", "결손금 보전", reductionUnsupported},
		{"일반주주 3주를 1주로 병합", "결손금 보전", reductionUnsupported},
		{"일부 주식 병합", "결손금 보전", reductionUnsupported},
		{"보통주 10주를 1주로 병합", "일부 주주 보유분 감자", reductionUnsupported},
		{"보통주 10주를 1주로 병합", "유상으로 주주에게 대가 지급", reductionUnsupported},
		{"보통주 10주를 1주로 병합, 유상", "증자 대금 상환", reductionUnsupported},
		{"보통주 10주를 1주로 무상병합", "유상증자 이후 유상감자", reductionUnsupported},
		{"보통주 10주를 동일한 액면주식 1주로 무상병합", "결손금 보전 및 향후 유상증자를 위한 재무구조 개선", reductionProportional},
		{"보통주 10주를 동일한 액면주식 1주로 무상병합", "누적 결손금의 일부 보전", reductionProportional},
		{"보통주 10주를 동일한 액면주식 1주로 무상병합", "결손금 보전 및 소액주주 보호", reductionProportional},
	}
	for _, tc := range cases {
		if got := classifyCapitalReduction(tc.method, tc.reason); got != tc.want {
			t.Errorf("classifyCapitalReduction(%q, %q) = %d, want %d", tc.method, tc.reason, got, tc.want)
		}
	}
}
