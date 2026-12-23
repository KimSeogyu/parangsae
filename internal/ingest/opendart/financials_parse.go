package opendart

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/url"
	"sort"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type ParseFinancialRowsRequest struct {
	Symbol      string
	FsDiv       string
	Rows        []FinancialRow
	RceptNo     string
	AvailableTs timeline.AvailableTs
}

type FinancialsRequest struct {
	CorpCode    string
	Symbol      string
	BsnsYear    string
	ReprtCode   string
	FsDiv       string
	RceptNo     string
	AvailableTs timeline.AvailableTs
}

type DividendsRequest struct {
	CorpCode    string
	Symbol      string
	IsPreferred bool
	BsnsYear    string
	ReprtCode   string
	RceptNo     string
	AvailableTs timeline.AvailableTs
}

type finPeriodKey struct {
	start timeline.Date
	end   timeline.Date
	code  string
}

type finMetricPeriodKey struct {
	metric string
	pk     finPeriodKey
}

type financialAccumulator struct {
	req           ParseFinancialRowsRequest
	fsDiv         string
	ocfByPeriod   map[finPeriodKey]int64
	capexByPeriod map[finPeriodKey]int64
	seenMetricVal map[finMetricPeriodKey]int64
	out           []pit.FundamentalRecord
}

func (a *financialAccumulator) addCapex(pk finPeriodKey, val int64) error {
	if val == math.MinInt64 {
		return fixed.ErrOverflow
	}
	if val < 0 {
		val = -val
	}
	if prev, dup := a.capexByPeriod[pk]; dup {
		if prev != val {
			return fmt.Errorf("opendart: conflicting duplicate CAPEX for %s %s (%d vs %d)", a.req.Symbol, pk.code, prev, val)
		}
		return nil
	}
	a.capexByPeriod[pk] = val
	return nil
}

func (a *financialAccumulator) addRow(row FinancialRow) error {
	if !strings.EqualFold(strings.TrimSpace(row.Currency), "KRW") {
		return nil
	}
	if !strings.EqualFold(strings.TrimSpace(row.FsDiv), a.fsDiv) {
		return nil
	}
	base := classifyFinancialMetric(row)
	if base == "" {
		return nil
	}
	val, ok := parseSignedKRWAmount(row.ThstrmAmount)
	if !ok {
		return nil
	}
	pStart, pEnd, err := periodSpanForReport(row.BsnsYear, row.ReprtCode)
	if err != nil {
		return nil
	}
	pk := finPeriodKey{start: pStart, end: pEnd, code: strings.TrimSpace(row.ReprtCode)}
	if base == "CAPEX" {
		return a.addCapex(pk, val)
	}
	mk := finMetricPeriodKey{metric: base, pk: pk}
	if prev, dup := a.seenMetricVal[mk]; dup {
		if prev != val {
			return fmt.Errorf("opendart: conflicting duplicate %s for %s %s (%d vs %d)", base, a.req.Symbol, pk.code, prev, val)
		}
		return nil
	}
	a.seenMetricVal[mk] = val
	if base == "OCF" {
		a.ocfByPeriod[pk] = val
	}
	rec, err := pit.ValidateFundamentalRecord(pit.FundamentalRecord{
		Symbol:      a.req.Symbol,
		Metric:      base + "_" + a.fsDiv,
		PeriodStart: pStart,
		PeriodEnd:   pEnd,
		ReportCode:  pk.code,
		FilingID:    a.req.RceptNo,
		Unit:        pit.UnitKRW,
		Value:       val,
		ScaleExp:    0,
		AvailableTs: a.req.AvailableTs,
	})
	if err != nil {
		return err
	}
	a.out = append(a.out, rec)
	return nil
}

func (a *financialAccumulator) appendFCF() error {
	fcfKeys := make([]finPeriodKey, 0, len(a.ocfByPeriod))
	for pk := range a.ocfByPeriod {
		if _, hasCapex := a.capexByPeriod[pk]; hasCapex {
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
		fcf, err := fixed.CheckedSub(a.ocfByPeriod[pk], a.capexByPeriod[pk])
		if err != nil {
			return err
		}
		rec, err := pit.ValidateFundamentalRecord(pit.FundamentalRecord{
			Symbol:      a.req.Symbol,
			Metric:      "FCF_" + a.fsDiv,
			PeriodStart: pk.start,
			PeriodEnd:   pk.end,
			ReportCode:  pk.code,
			FilingID:    a.req.RceptNo,
			Unit:        pit.UnitKRW,
			Value:       fcf,
			ScaleExp:    0,
			AvailableTs: a.req.AvailableTs,
		})
		if err != nil {
			return err
		}
		a.out = append(a.out, rec)
	}
	return nil
}

func validateFinancialParseRequest(symbol, rceptNo string, availableTs timeline.AvailableTs) error {
	if err := ValidateKRXSymbol(symbol); err != nil {
		return err
	}
	if err := ValidateRceptNo(rceptNo); err != nil {
		return err
	}
	if availableTs.Micros() <= 0 {
		return fmt.Errorf("opendart: positive available_ts required for %s", rceptNo)
	}
	return nil
}

func ParseFinancialRows(req ParseFinancialRowsRequest) ([]pit.FundamentalRecord, error) {
	if err := validateFinancialParseRequest(req.Symbol, req.RceptNo, req.AvailableTs); err != nil {
		return nil, err
	}
	fsDiv := strings.ToUpper(strings.TrimSpace(req.FsDiv))
	if fsDiv != "CFS" && fsDiv != "OFS" {
		return nil, fmt.Errorf("opendart: invalid fs_div %q", fsDiv)
	}
	acc := financialAccumulator{
		req:           req,
		fsDiv:         fsDiv,
		ocfByPeriod:   make(map[finPeriodKey]int64),
		capexByPeriod: make(map[finPeriodKey]int64),
		seenMetricVal: make(map[finMetricPeriodKey]int64),
	}
	for _, row := range req.Rows {
		if err := acc.addRow(row); err != nil {
			return nil, err
		}
	}
	if err := acc.appendFCF(); err != nil {
		return nil, err
	}
	return acc.out, nil
}

func (c *Client) FetchFinancials(ctx context.Context, req FinancialsRequest) ([]pit.FundamentalRecord, error) {
	if err := ValidateCorpCode(req.CorpCode); err != nil {
		return nil, err
	}
	q := url.Values{}
	q.Set("corp_code", req.CorpCode)
	q.Set("bsns_year", req.BsnsYear)
	q.Set("reprt_code", req.ReprtCode)
	q.Set("fs_div", req.FsDiv)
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
	return ParseFinancialRows(ParseFinancialRowsRequest{
		Symbol:      req.Symbol,
		FsDiv:       req.FsDiv,
		Rows:        resp.List,
		RceptNo:     req.RceptNo,
		AvailableTs: req.AvailableTs,
	})
}

func (c *Client) FetchDividends(ctx context.Context, req DividendsRequest) ([]pit.FundamentalRecord, error) {
	if err := ValidateCorpCode(req.CorpCode); err != nil {
		return nil, err
	}
	q := url.Values{}
	q.Set("corp_code", req.CorpCode)
	q.Set("bsns_year", req.BsnsYear)
	q.Set("reprt_code", req.ReprtCode)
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
	return ParseDividendRows(ParseDividendRowsRequest{
		Symbol:      req.Symbol,
		IsPreferred: req.IsPreferred,
		ReprtCode:   req.ReprtCode,
		Rows:        resp.List,
		RceptNo:     req.RceptNo,
		AvailableTs: req.AvailableTs,
	})
}
