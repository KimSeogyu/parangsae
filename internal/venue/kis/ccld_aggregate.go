package kis

import (
	"fmt"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/spec"
)

type kisDailyCcldRow struct {
	OrdDt      string `json:"ord_dt"`
	OrdTmd     string `json:"ord_tmd"`
	CcldTmd    string `json:"ccld_tmd"`
	OrdGnoBrno string `json:"ord_gno_brno"`
	Odno       string `json:"odno"`
	Pdno       string `json:"pdno"`
	SllBuyDvsn string `json:"sll_buy_dvsn_cd"`
	OrdQty     string `json:"ord_qty"`
	OrdUnpr    string `json:"ord_unpr"`
	TotCcldQty string `json:"tot_ccld_qty"`
	TotCcldAmt string `json:"tot_ccld_amt"`
	CcldQty    string `json:"ccld_qty"`
	CcldUnpr   string `json:"ccld_unpr"`
	RmnQty     string `json:"rmn_qty"`
	CnclYn     string `json:"cncl_yn"`
	AvgPrvs    string `json:"avg_prvs"`
}

func normalizeDailyCcldRow(r kisDailyCcldRow) kisDailyCcldRow {
	return kisDailyCcldRow{
		OrdDt:      strings.TrimSpace(r.OrdDt),
		OrdTmd:     strings.TrimSpace(r.OrdTmd),
		CcldTmd:    strings.TrimSpace(r.CcldTmd),
		OrdGnoBrno: strings.TrimSpace(r.OrdGnoBrno),
		Odno:       strings.TrimSpace(r.Odno),
		Pdno:       strings.TrimSpace(r.Pdno),
		SllBuyDvsn: strings.TrimSpace(r.SllBuyDvsn),
		OrdQty:     strings.TrimSpace(r.OrdQty),
		OrdUnpr:    strings.TrimSpace(r.OrdUnpr),
		TotCcldQty: strings.TrimSpace(r.TotCcldQty),
		TotCcldAmt: strings.TrimSpace(r.TotCcldAmt),
		CcldQty:    strings.TrimSpace(r.CcldQty),
		CcldUnpr:   strings.TrimSpace(r.CcldUnpr),
		RmnQty:     strings.TrimSpace(r.RmnQty),
		CnclYn:     strings.ToUpper(strings.TrimSpace(r.CnclYn)),
		AvgPrvs:    strings.TrimSpace(r.AvgPrvs),
	}
}

type aggregatedCcldOrder struct {
	OrgNo        string
	Odno         string
	OrdDt        string
	OrdTmd       string
	Symbol       string
	Side         spec.Side
	OrderQty     fixed.Int128
	LimitPrice   fixed.Int128
	FilledQty    fixed.Int128
	RemainingQty fixed.Int128
	AvgFillPrice fixed.Int128
	CumNotional  fixed.Int128
	Fills        []execution.FillReport
	IsCanceled   bool
	State        spec.OrderState
}

type rawCcldFill struct {
	ordDt   string
	ccldTmd string
	qty     fixed.Int128
	price   fixed.Int128
}

type ccldOrderAccumulator struct {
	orgNo                 string
	odno                  string
	ordDt                 string
	ordTmd                string
	symbol                string
	side                  spec.Side
	hasOrdQty             bool
	maxOrdQty             fixed.Int128
	limitPrice            fixed.Int128
	maxTotCcldQty         fixed.Int128
	bestTotForAmt         fixed.Int128
	maxTotCcldAmt         fixed.Int128
	sumCcldQty            fixed.Int128
	dedupSumCcldQty       fixed.Int128
	hasRmnQty             bool
	minRmnQty             fixed.Int128
	isCanceled            bool
	bestTotForAvg         fixed.Int128
	avgFromMaxTot         fixed.Int128
	lastPosAvgPrvs        fixed.Int128
	lastPosCcldUnpr       fixed.Int128
	weightedNotional      fixed.Int128
	weightedQty           fixed.Int128
	dedupWeightedNotional fixed.Int128
	dedupWeightedQty      fixed.Int128
	rawFills              []rawCcldFill
}

func findOrCreateCcldAcc(ordered *[]*ccldOrderAccumulator, byOdno map[string][]*ccldOrderAccumulator, odno, orgNo string) *ccldOrderAccumulator {
	for _, cand := range byOdno[odno] {
		if cand.orgNo == orgNo || cand.orgNo == "" || orgNo == "" {
			if cand.orgNo == "" && orgNo != "" {
				cand.orgNo = orgNo
			}
			return cand
		}
	}
	acc := &ccldOrderAccumulator{orgNo: orgNo, odno: odno}
	*ordered = append(*ordered, acc)
	byOdno[odno] = append(byOdno[odno], acc)
	return acc
}

func parseCcldSide(odno, raw string) (spec.Side, error) {
	switch strings.TrimSpace(raw) {
	case "":
		return "", nil
	case "01":
		return spec.SideSell, nil
	case "02":
		return spec.SideBuy, nil
	default:
		return "", fmt.Errorf("kis ccld order %s: invalid sll_buy_dvsn_cd %q", odno, raw)
	}
}

func applyCcldIdentity(acc *ccldOrderAccumulator, row kisDailyCcldRow) error {
	if row.OrdDt != "" && acc.ordDt == "" {
		acc.ordDt = row.OrdDt
	}
	if row.OrdTmd != "" && acc.ordTmd == "" {
		acc.ordTmd = row.OrdTmd
	}
	if row.Pdno != "" {
		if acc.symbol == "" {
			acc.symbol = row.Pdno
		} else if acc.symbol != row.Pdno {
			return fmt.Errorf("%w: conflicting pdno %q vs %q on %s", ErrPayloadInvalid, acc.symbol, row.Pdno, acc.odno)
		}
	}
	rowSide, err := parseCcldSide(acc.odno, row.SllBuyDvsn)
	if err != nil {
		return err
	}
	if rowSide != "" {
		if acc.side == "" {
			acc.side = rowSide
		} else if acc.side != rowSide {
			return fmt.Errorf("%w: conflicting side on %s", ErrPayloadInvalid, acc.odno)
		}
	}
	return nil
}

func applyCcldOrderAndTotal(acc *ccldOrderAccumulator, row kisDailyCcldRow) (fixed.Int128, fixed.Int128, error) {
	var rowOrdQty fixed.Int128
	if row.OrdQty != "" {
		ordQty, err := parseKISQty(row.OrdQty)
		if err != nil {
			return fixed.Int128{}, fixed.Int128{}, fmt.Errorf("kis ccld order %s ord_qty %q: %w", acc.odno, row.OrdQty, err)
		}
		rowOrdQty = ordQty
		acc.hasOrdQty = true
		if rowOrdQty.Cmp(acc.maxOrdQty) > 0 {
			acc.maxOrdQty = rowOrdQty
		}
	}
	if row.OrdUnpr != "" && acc.limitPrice.IsZero() {
		ordUnpr, err := parseKISPrice(row.OrdUnpr)
		if err != nil {
			return fixed.Int128{}, fixed.Int128{}, fmt.Errorf("kis ccld order %s ord_unpr %q: %w", acc.odno, row.OrdUnpr, err)
		}
		acc.limitPrice = ordUnpr
	}
	rowTotQty, err := applyCcldTotQty(acc, row.TotCcldQty, rowOrdQty)
	if err != nil {
		return fixed.Int128{}, fixed.Int128{}, err
	}
	return rowOrdQty, rowTotQty, nil
}

func applyCcldTotQty(acc *ccldOrderAccumulator, raw string, rowOrdQty fixed.Int128) (fixed.Int128, error) {
	if raw == "" {
		return fixed.Int128{}, nil
	}
	totQty, err := parseKISQty(raw)
	if err != nil {
		return fixed.Int128{}, fmt.Errorf("kis ccld order %s tot_ccld_qty %q: %w", acc.odno, raw, err)
	}
	if rowOrdQty.Sign() > 0 && totQty.Cmp(rowOrdQty) > 0 {
		return fixed.Int128{}, fmt.Errorf("%w: inconsistent ccld quantities ord=%s filled=%s", ErrPayloadInvalid, rowOrdQty, totQty)
	}
	if totQty.Cmp(acc.maxTotCcldQty) > 0 {
		acc.maxTotCcldQty = totQty
	}
	return totQty, nil
}

func applyCcldQuantities(acc *ccldOrderAccumulator, row kisDailyCcldRow, isDupRow bool) (fixed.Int128, fixed.Int128, error) {
	rowOrdQty, rowTotQty, err := applyCcldOrderAndTotal(acc, row)
	if err != nil {
		return fixed.Int128{}, fixed.Int128{}, err
	}
	if row.TotCcldAmt != "" {
		amt, err := parseCcldDecimal(acc.odno, "tot_ccld_amt", row.TotCcldAmt)
		if err != nil {
			return fixed.Int128{}, fixed.Int128{}, err
		}
		if amt.Sign() > 0 && (rowTotQty.Cmp(acc.bestTotForAmt) > 0 || (rowTotQty == acc.bestTotForAmt && amt.Cmp(acc.maxTotCcldAmt) > 0)) {
			acc.bestTotForAmt = rowTotQty
			acc.maxTotCcldAmt = amt
		}
	}
	rowFillQty, err := applyCcldRowFillQty(acc, row.CcldQty, isDupRow)
	if err != nil {
		return fixed.Int128{}, fixed.Int128{}, err
	}
	if err := applyCcldRemainingQty(acc, row.RmnQty, rowOrdQty); err != nil {
		return fixed.Int128{}, fixed.Int128{}, err
	}
	if row.CnclYn == "Y" {
		acc.isCanceled = true
	}
	return rowTotQty, rowFillQty, nil
}

func applyCcldRowFillQty(acc *ccldOrderAccumulator, raw string, isDupRow bool) (fixed.Int128, error) {
	if raw == "" {
		return fixed.Int128{}, nil
	}
	cq, err := parseKISQty(raw)
	if err != nil {
		return fixed.Int128{}, fmt.Errorf("kis ccld order %s ccld_qty %q: %w", acc.odno, raw, err)
	}
	sumQty, err := acc.sumCcldQty.Add(cq)
	if err != nil {
		return fixed.Int128{}, err
	}
	acc.sumCcldQty = sumQty
	if !isDupRow {
		dSum, err := acc.dedupSumCcldQty.Add(cq)
		if err != nil {
			return fixed.Int128{}, err
		}
		acc.dedupSumCcldQty = dSum
	}
	return cq, nil
}

func applyCcldRemainingQty(acc *ccldOrderAccumulator, raw string, rowOrdQty fixed.Int128) error {
	if raw == "" {
		return nil
	}
	rmnQty, err := parseKISQty(raw)
	if err != nil {
		return fmt.Errorf("kis ccld order %s rmn_qty %q: %w", acc.odno, raw, err)
	}
	if rowOrdQty.Sign() > 0 && rmnQty.Cmp(rowOrdQty) > 0 {
		return fmt.Errorf("%w: inconsistent ccld quantities ord=%s rmn=%s", ErrPayloadInvalid, rowOrdQty, rmnQty)
	}
	if !acc.hasRmnQty || rmnQty.Cmp(acc.minRmnQty) < 0 {
		acc.minRmnQty = rmnQty
		acc.hasRmnQty = true
	}
	return nil
}

func aggregateDailyCcldRows(rows []kisDailyCcldRow) ([]aggregatedCcldOrder, error) {
	var ordered []*ccldOrderAccumulator
	byOdno := make(map[string][]*ccldOrderAccumulator)
	seenRows := make(map[kisDailyCcldRow]bool, len(rows))

	for _, rawRow := range rows {
		row := normalizeDailyCcldRow(rawRow)
		if row.Odno == "" {
			continue
		}
		isDupRow := seenRows[row]
		seenRows[row] = true
		acc := findOrCreateCcldAcc(&ordered, byOdno, row.Odno, row.OrdGnoBrno)
		if err := applyCcldIdentity(acc, row); err != nil {
			return nil, err
		}
		rowTotQty, rowFillQty, err := applyCcldQuantities(acc, row, isDupRow)
		if err != nil {
			return nil, err
		}
		pctx := ccldPriceContext{totQty: rowTotQty, fillQty: rowFillQty, isDupRow: isDupRow}
		if err := applyCcldPrices(acc, row, pctx); err != nil {
			return nil, err
		}
	}

	out := make([]aggregatedCcldOrder, 0, len(ordered))
	for _, acc := range ordered {
		order, err := finalizeCcldOrder(acc)
		if err != nil {
			return nil, err
		}
		out = append(out, order)
	}
	return out, nil
}
