package opendart

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type FinancialRow struct {
	RceptNo      string `json:"rcept_no"`
	ReprtCode    string `json:"reprt_code"`
	BsnsYear     string `json:"bsns_year"`
	CorpCode     string `json:"corp_code"`
	SjDiv        string `json:"sj_div"`
	AccountID    string `json:"account_id"`
	AccountNm    string `json:"account_nm"`
	ThstrmAmount string `json:"thstrm_amount"`
	Currency     string `json:"currency"`
	FsDiv        string `json:"fs_div"`
}

type DividendRow struct {
	RceptNo  string `json:"rcept_no"`
	Se       string `json:"se"`
	StockKnd string `json:"stock_knd"`
	Thstrm   string `json:"thstrm"`
	StlmDt   string `json:"stlm_dt"`
}

func (c *Client) fetchJSONRaw(ctx context.Context, endpoint string, q url.Values) ([]byte, bool, error) {
	q.Set("crtfc_key", c.key)
	statusCode, body, err := c.getBounded(ctx, endpoint, q, MaxJSONResponseBytes)
	if err != nil {
		return nil, false, err
	}
	if statusCode != http.StatusOK {
		return nil, false, c.scrub(fmt.Errorf("opendart %s status=%d", endpoint, statusCode))
	}
	var env struct {
		Status  string `json:"status"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(body, &env); err != nil {
		return nil, false, c.scrub(err)
	}
	if env.Status == "013" {
		return nil, true, nil
	}
	if env.Status != "" && env.Status != "000" {
		return nil, false, c.scrub(fmt.Errorf("opendart %s: status=%s message=%s", endpoint, env.Status, env.Message))
	}
	return body, false, nil
}

func stripKRWAmountSign(s string) (string, bool) {
	if strings.HasPrefix(s, "(") && strings.HasSuffix(s, ")") {
		return strings.TrimSpace(s[1 : len(s)-1]), true
	}
	for _, pfx := range []string{"-", "△", "▲"} {
		if strings.HasPrefix(s, pfx) {
			return strings.TrimSpace(strings.TrimPrefix(s, pfx)), true
		}
	}
	if strings.HasPrefix(s, "+") {
		return strings.TrimSpace(strings.TrimPrefix(s, "+")), false
	}
	return s, false
}

func isAllASCIIDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func parseSignedKRWAmount(raw string) (int64, bool) {
	s := strings.TrimSpace(raw)
	if s == "" || s == "-" {
		return 0, false
	}
	s, neg := stripKRWAmountSign(s)
	s = strings.ReplaceAll(strings.TrimSpace(s), ",", "")
	if !isAllASCIIDigits(s) {
		return 0, false
	}
	v, err := strconv.ParseInt(s, 10, 64)
	if err != nil || v < 0 {
		return 0, false
	}
	if neg {
		return -v, true
	}
	return v, true
}

func periodSpanForReport(bsnsYear, reprtCode string) (timeline.Date, timeline.Date, error) {
	y, err := strconv.Atoi(strings.TrimSpace(bsnsYear))
	if err != nil || y < 1990 || y > 2100 {
		return timeline.Date{}, timeline.Date{}, fmt.Errorf("opendart: invalid bsns_year %q", bsnsYear)
	}
	switch strings.TrimSpace(reprtCode) {
	case "11013":
		return timeline.MakeDate(y, time.January, 1), timeline.MakeDate(y, time.March, 31), nil
	case "11012":
		return timeline.MakeDate(y, time.January, 1), timeline.MakeDate(y, time.June, 30), nil
	case "11014":
		return timeline.MakeDate(y, time.January, 1), timeline.MakeDate(y, time.September, 30), nil
	case "11011":
		return timeline.MakeDate(y, time.January, 1), timeline.MakeDate(y, time.December, 31), nil
	default:
		return timeline.Date{}, timeline.Date{}, fmt.Errorf("opendart: unsupported reprt_code %q", reprtCode)
	}
}

func classifyIncomeMetric(id, nm string) string {
	const customID = "-표준계정코드 미사용-"
	if id == "ifrs-full_Revenue" || (id == customID && nm == "매출액") {
		return "REVENUE"
	}
	if id == "dart_OperatingIncomeLoss" || (id == customID && (nm == "영업이익" || nm == "영업이익(손실)")) {
		return "OP_INCOME"
	}
	if id == "ifrs-full_ProfitLoss" || (id == customID && (nm == "당기순이익" || nm == "당기순이익(손실)")) {
		return "NET_INCOME"
	}
	return ""
}

func classifyCashFlowMetric(id, nm string) string {
	const customID = "-표준계정코드 미사용-"
	if id == "ifrs-full_CashFlowsFromUsedInOperatingActivities" || (id == customID && nm == "영업활동현금흐름") {
		return "OCF"
	}
	if id == "ifrs-full_PurchaseOfPropertyPlantAndEquipment" || (id == customID && nm == "유형자산의취득") {
		return "CAPEX"
	}
	return ""
}

func classifyBalanceSheetMetric(id, nm string) string {
	const customID = "-표준계정코드 미사용-"
	if id == "ifrs-full_Assets" || (id == customID && nm == "자산총계") {
		return "TOTAL_ASSETS"
	}
	if id == "ifrs-full_Equity" || (id == customID && nm == "자본총계") {
		return "TOTAL_EQUITY"
	}
	return ""
}

func classifyFinancialMetric(row FinancialRow) string {
	id := strings.TrimSpace(row.AccountID)
	sj := strings.ToUpper(strings.TrimSpace(row.SjDiv))
	nm := strings.ReplaceAll(strings.TrimSpace(row.AccountNm), " ", "")
	switch sj {
	case "IS", "CIS":
		return classifyIncomeMetric(id, nm)
	case "CF":
		return classifyCashFlowMetric(id, nm)
	case "BS":
		return classifyBalanceSheetMetric(id, nm)
	default:
		return ""
	}
}

type ParseDividendRowsRequest struct {
	Symbol      string
	IsPreferred bool
	ReprtCode   string
	Rows        []DividendRow
	RceptNo     string
	AvailableTs timeline.AvailableTs
}

func parseSingleDividendRow(req ParseDividendRowsRequest, wantStock string, row DividendRow) (pit.FundamentalRecord, bool, error) {
	if strings.ReplaceAll(strings.TrimSpace(row.Se), " ", "") != "주당현금배당금(원)" {
		return pit.FundamentalRecord{}, false, nil
	}
	if strings.TrimSpace(row.StockKnd) != wantStock {
		return pit.FundamentalRecord{}, false, nil
	}
	dps, ok := parseSignedKRWAmount(row.Thstrm)
	if !ok || dps < 0 {
		return pit.FundamentalRecord{}, false, nil
	}
	stlmDt, err := timeline.ParseDate(strings.TrimSpace(row.StlmDt))
	if err != nil {
		return pit.FundamentalRecord{}, false, nil
	}
	rec, err := pit.ValidateFundamentalRecord(pit.FundamentalRecord{
		Symbol:      req.Symbol,
		Metric:      "DPS_KRW",
		PeriodStart: timeline.MakeDate(stlmDt.Year(), time.January, 1),
		PeriodEnd:   stlmDt,
		ReportCode:  strings.TrimSpace(req.ReprtCode),
		FilingID:    req.RceptNo,
		Unit:        pit.UnitKRW,
		Value:       dps,
		ScaleExp:    0,
		AvailableTs: req.AvailableTs,
	})
	return rec, err == nil, err
}

func ParseDividendRows(req ParseDividendRowsRequest) ([]pit.FundamentalRecord, error) {
	if err := validateFinancialParseRequest(req.Symbol, req.RceptNo, req.AvailableTs); err != nil {
		return nil, err
	}
	wantStock := "보통주"
	if req.IsPreferred {
		wantStock = "우선주"
	}
	var out []pit.FundamentalRecord
	for _, row := range req.Rows {
		rec, ok, err := parseSingleDividendRow(req, wantStock, row)
		if err != nil {
			return nil, err
		}
		if ok {
			out = append(out, rec)
		}
	}
	return out, nil
}
