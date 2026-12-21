package opendart

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"parangsae/internal/fixed"
	"parangsae/internal/pit"
	"parangsae/internal/timeline"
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

func parseSignedKRWAmount(raw string) (int64, bool) {
	s := strings.TrimSpace(raw)
	if s == "" || s == "-" {
		return 0, false
	}
	neg := false
	hasSign := false
	if strings.HasPrefix(s, "(") && strings.HasSuffix(s, ")") {
		neg = true
		hasSign = true
		s = strings.TrimSpace(s[1 : len(s)-1])
	}
	if !hasSign {
		for _, pfx := range []string{"-", "△", "▲"} {
			if strings.HasPrefix(s, pfx) {
				neg = true
				hasSign = true
				s = strings.TrimSpace(strings.TrimPrefix(s, pfx))
				break
			}
		}
	}
	if !hasSign && strings.HasPrefix(s, "+") {
		s = strings.TrimSpace(strings.TrimPrefix(s, "+"))
	}
	s = strings.ReplaceAll(strings.TrimSpace(s), ",", "")
	if s == "" {
		return 0, false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, false
		}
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

func classifyFinancialMetric(row FinancialRow) string {
	id := strings.TrimSpace(row.AccountID)
	sj := strings.ToUpper(strings.TrimSpace(row.SjDiv))
	nm := strings.ReplaceAll(strings.TrimSpace(row.AccountNm), " ", "")

	switch {
	case (sj == "IS" || sj == "CIS") && (id == "ifrs-full_Revenue" || (id == "-표준계정코드 미사용-" && nm == "매출액")):
		return "REVENUE"
	case (sj == "IS" || sj == "CIS") && (id == "dart_OperatingIncomeLoss" || (id == "-표준계정코드 미사용-" && (nm == "영업이익" || nm == "영업이익(손실)"))):
		return "OP_INCOME"
	case (sj == "IS" || sj == "CIS") && (id == "ifrs-full_ProfitLoss" || (id == "-표준계정코드 미사용-" && (nm == "당기순이익" || nm == "당기순이익(손실)"))):
		return "NET_INCOME"
	case sj == "CF" && (id == "ifrs-full_CashFlowsFromUsedInOperatingActivities" || (id == "-표준계정코드 미사용-" && nm == "영업활동현금흐름")):
		return "OCF"
	case sj == "CF" && (id == "ifrs-full_PurchaseOfPropertyPlantAndEquipment" || (id == "-표준계정코드 미사용-" && nm == "유형자산의취득")):
		return "CAPEX"
	case sj == "BS" && (id == "ifrs-full_Assets" || (id == "-표준계정코드 미사용-" && nm == "자산총계")):
		return "TOTAL_ASSETS"
	case sj == "BS" && (id == "ifrs-full_Equity" || (id == "-표준계정코드 미사용-" && nm == "자본총계")):
		return "TOTAL_EQUITY"
	default:
		return ""
	}
}

func ParseFinancialRows(symbol, fsDiv string, rows []FinancialRow, rceptNo string, availableTs timeline.AvailableTs) ([]pit.FundamentalRecord, error) {
	if err := ValidateKRXSymbol(symbol); err != nil {
		return nil, err
	}
	fsDiv = strings.ToUpper(strings.TrimSpace(fsDiv))
	if fsDiv != "CFS" && fsDiv != "OFS" {
		return nil, fmt.Errorf("opendart: invalid fs_div %q", fsDiv)
	}
	if err := ValidateRceptNo(rceptNo); err != nil {
		return nil, err
	}
	if availableTs.Micros() <= 0 {
		return nil, fmt.Errorf("opendart: positive available_ts required for %s", rceptNo)
	}
	var out []pit.FundamentalRecord
	type periodKey struct {
		start timeline.Date
		end   timeline.Date
		code  string
	}
	type metricPeriodKey struct {
		metric string
		pk     periodKey
	}
	ocfByPeriod := make(map[periodKey]int64)
	capexByPeriod := make(map[periodKey]int64)
	seenMetricVal := make(map[metricPeriodKey]int64)

	for _, row := range rows {
		if !strings.EqualFold(strings.TrimSpace(row.Currency), "KRW") {
			continue
		}
		if !strings.EqualFold(strings.TrimSpace(row.FsDiv), fsDiv) {
			continue
		}
		base := classifyFinancialMetric(row)
		if base == "" {
			continue
		}
		val, ok := parseSignedKRWAmount(row.ThstrmAmount)
		if !ok {
			continue
		}
		pStart, pEnd, err := periodSpanForReport(row.BsnsYear, row.ReprtCode)
		if err != nil {
			continue
		}
		pk := periodKey{start: pStart, end: pEnd, code: strings.TrimSpace(row.ReprtCode)}
		if base == "CAPEX" {
			if val == math.MinInt64 {
				return nil, fixed.ErrOverflow
			}
			if val < 0 {
				val = -val
			}
			if prev, dup := capexByPeriod[pk]; dup {
				if prev != val {
					return nil, fmt.Errorf("opendart: conflicting duplicate CAPEX for %s %s (%d vs %d)", symbol, pk.code, prev, val)
				}
				continue
			}
			capexByPeriod[pk] = val
			continue
		}
		mk := metricPeriodKey{metric: base, pk: pk}
		if prev, dup := seenMetricVal[mk]; dup {
			if prev != val {
				return nil, fmt.Errorf("opendart: conflicting duplicate %s for %s %s (%d vs %d)", base, symbol, pk.code, prev, val)
			}
			continue
		}
		seenMetricVal[mk] = val
		if base == "OCF" {
			ocfByPeriod[pk] = val
		}
		rec, err := pit.ValidateFundamentalRecord(pit.FundamentalRecord{
			Symbol:      symbol,
			Metric:      base + "_" + fsDiv,
			PeriodStart: pStart,
			PeriodEnd:   pEnd,
			ReportCode:  pk.code,
			FilingID:    rceptNo,
			Unit:        pit.UnitKRW,
			Value:       val,
			ScaleExp:    0,
			AvailableTs: availableTs,
		})
		if err != nil {
			return nil, err
		}
		out = append(out, rec)
	}
	fcfKeys := make([]periodKey, 0, len(ocfByPeriod))
	for pk := range ocfByPeriod {
		if _, hasCapex := capexByPeriod[pk]; hasCapex {
			fcfKeys = append(fcfKeys, pk)
		}
	}
	sort.Slice(fcfKeys, func(i, j int) bool {
		if fcfKeys[i].end.Int() != fcfKeys[j].end.Int() {
			return fcfKeys[i].end.Int() < fcfKeys[j].end.Int()
		}
		if fcfKeys[i].start.Int() != fcfKeys[j].start.Int() {
			return fcfKeys[i].start.Int() < fcfKeys[j].start.Int()
		}
		return fcfKeys[i].code < fcfKeys[j].code
	})
	for _, pk := range fcfKeys {
		ocf := ocfByPeriod[pk]
		capex := capexByPeriod[pk]
		fcf, err := fixed.CheckedSub(ocf, capex)
		if err != nil {
			return nil, err
		}
		rec, err := pit.ValidateFundamentalRecord(pit.FundamentalRecord{
			Symbol:      symbol,
			Metric:      "FCF_" + fsDiv,
			PeriodStart: pk.start,
			PeriodEnd:   pk.end,
			ReportCode:  pk.code,
			FilingID:    rceptNo,
			Unit:        pit.UnitKRW,
			Value:       fcf,
			ScaleExp:    0,
			AvailableTs: availableTs,
		})
		if err != nil {
			return nil, err
		}
		out = append(out, rec)
	}
	return out, nil
}

func ParseDividendRows(symbol string, isPreferred bool, reprtCode string, rows []DividendRow, rceptNo string, availableTs timeline.AvailableTs) ([]pit.FundamentalRecord, error) {
	if err := ValidateKRXSymbol(symbol); err != nil {
		return nil, err
	}
	if err := ValidateRceptNo(rceptNo); err != nil {
		return nil, err
	}
	if availableTs.Micros() <= 0 {
		return nil, fmt.Errorf("opendart: positive available_ts required for %s", rceptNo)
	}
	wantStock := "보통주"
	if isPreferred {
		wantStock = "우선주"
	}
	var out []pit.FundamentalRecord
	for _, row := range rows {
		se := strings.ReplaceAll(strings.TrimSpace(row.Se), " ", "")
		if se != "주당현금배당금(원)" {
			continue
		}
		if strings.TrimSpace(row.StockKnd) != wantStock {
			continue
		}
		dps, ok := parseSignedKRWAmount(row.Thstrm)
		if !ok || dps < 0 {
			continue
		}
		stlmDt, err := timeline.ParseDate(strings.TrimSpace(row.StlmDt))
		if err != nil {
			continue
		}
		rec, err := pit.ValidateFundamentalRecord(pit.FundamentalRecord{
			Symbol:      symbol,
			Metric:      "DPS_KRW",
			PeriodStart: timeline.MakeDate(stlmDt.Year(), time.January, 1),
			PeriodEnd:   stlmDt,
			ReportCode:  strings.TrimSpace(reprtCode),
			FilingID:    rceptNo,
			Unit:        pit.UnitKRW,
			Value:       dps,
			ScaleExp:    0,
			AvailableTs: availableTs,
		})
		if err != nil {
			return nil, err
		}
		out = append(out, rec)
	}
	return out, nil
}

func (c *Client) FetchFinancials(ctx context.Context, corpCode, symbol, bsnsYear, reprtCode, fsDiv, rceptNo string, availableTs timeline.AvailableTs) ([]pit.FundamentalRecord, error) {
	if err := ValidateCorpCode(corpCode); err != nil {
		return nil, err
	}
	q := url.Values{}
	q.Set("corp_code", corpCode)
	q.Set("bsns_year", bsnsYear)
	q.Set("reprt_code", reprtCode)
	q.Set("fs_div", fsDiv)
	body, empty, err := c.fetchJSONRaw(ctx, "/api/fnlttSinglAcntAll.json", q)
	if err != nil || empty {
		return nil, err
	}
	var resp struct {
		List []FinancialRow `json:"list"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, c.scrub(err)
	}
	return ParseFinancialRows(symbol, fsDiv, resp.List, rceptNo, availableTs)
}

func (c *Client) FetchDividends(ctx context.Context, corpCode, symbol string, isPreferred bool, bsnsYear, reprtCode, rceptNo string, availableTs timeline.AvailableTs) ([]pit.FundamentalRecord, error) {
	if err := ValidateCorpCode(corpCode); err != nil {
		return nil, err
	}
	q := url.Values{}
	q.Set("corp_code", corpCode)
	q.Set("bsns_year", bsnsYear)
	q.Set("reprt_code", reprtCode)
	body, empty, err := c.fetchJSONRaw(ctx, "/api/alotMatter.json", q)
	if err != nil || empty {
		return nil, err
	}
	var resp struct {
		List []DividendRow `json:"list"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, c.scrub(err)
	}
	return ParseDividendRows(symbol, isPreferred, reprtCode, resp.List, rceptNo, availableTs)
}
