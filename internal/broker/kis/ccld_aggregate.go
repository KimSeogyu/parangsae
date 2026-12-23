package kis

import (
	"fmt"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/ledger"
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
	OrgNo           string
	Odno            string
	OrdDt           string
	OrdTmd          string
	Symbol          string
	Side            ledger.Side
	OrderQty        fixed.Qty
	FilledQty       fixed.Qty
	RemainingQty    fixed.Qty
	AvgFillPrice    fixed.Price
	CumFillNotional fixed.Notional
	IsCanceled      bool
	State           execution.OrderState
}

type ccldOrderAccumulator struct {
	orgNo                      string
	odno                       string
	ordDt                      string
	ordTmd                     string
	symbol                     string
	side                       ledger.Side
	hasOrdQty                  bool
	maxOrdTicks                int64
	maxTotCcldTicks            int64
	bestTotForAmt              int64
	maxTotCcldAmtTicks         int64
	sumCcldTicks               int64
	dedupSumCcldTicks          int64
	hasRmnQty                  bool
	minRmnTicks                int64
	isCanceled                 bool
	bestTotForAvg              int64
	avgFromMaxTot              fixed.Price
	lastPosAvgPrvs             fixed.Price
	lastPosCcldUnpr            fixed.Price
	weightedNotionalTicks      int64
	weightedQtyTicks           int64
	dedupWeightedNotionalTicks int64
	dedupWeightedQtyTicks      int64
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

func parseCcldSide(odno, raw string) (ledger.Side, error) {
	switch strings.TrimSpace(raw) {
	case "":
		return 0, nil
	case "01":
		return ledger.SideSell, nil
	case "02":
		return ledger.SideBuy, nil
	default:
		return 0, fmt.Errorf("kis ccld order %s: invalid sll_buy_dvsn_cd %q", odno, raw)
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
			return fmt.Errorf("%w: conflicting pdno %q vs %q on %s", execution.ErrPayloadInvalid, acc.symbol, row.Pdno, acc.odno)
		}
	}
	rowSide, err := parseCcldSide(acc.odno, row.SllBuyDvsn)
	if err != nil {
		return err
	}
	if rowSide != 0 {
		if acc.side == 0 {
			acc.side = rowSide
		} else if acc.side != rowSide {
			return fmt.Errorf("%w: conflicting side on %s", execution.ErrPayloadInvalid, acc.odno)
		}
	}
	return nil
}

func applyCcldOrderAndTotal(acc *ccldOrderAccumulator, row kisDailyCcldRow) (int64, int64, error) {
	var rowOrdTicks, rowTotTicks int64
	if row.OrdQty != "" {
		ordQty, err := parseKISQty(row.OrdQty)
		if err != nil {
			return 0, 0, fmt.Errorf("kis ccld order %s ord_qty %q: %w", acc.odno, row.OrdQty, err)
		}
		rowOrdTicks = ordQty.Ticks()
		acc.hasOrdQty = true
		if rowOrdTicks > acc.maxOrdTicks {
			acc.maxOrdTicks = rowOrdTicks
		}
	}
	if row.TotCcldQty != "" {
		totQty, err := parseKISQty(row.TotCcldQty)
		if err != nil {
			return 0, 0, fmt.Errorf("kis ccld order %s tot_ccld_qty %q: %w", acc.odno, row.TotCcldQty, err)
		}
		rowTotTicks = totQty.Ticks()
		if rowOrdTicks > 0 && rowTotTicks > rowOrdTicks {
			return 0, 0, fmt.Errorf("%w: inconsistent ccld quantities ord=%d filled=%d", execution.ErrPayloadInvalid, rowOrdTicks, rowTotTicks)
		}
		if rowTotTicks > acc.maxTotCcldTicks {
			acc.maxTotCcldTicks = rowTotTicks
		}
	}
	return rowOrdTicks, rowTotTicks, nil
}

func applyCcldQuantities(acc *ccldOrderAccumulator, row kisDailyCcldRow, isDupRow bool) (int64, fixed.Qty, error) {
	rowOrdTicks, rowTotTicks, err := applyCcldOrderAndTotal(acc, row)
	if err != nil {
		return 0, fixed.Qty{}, err
	}
	if row.TotCcldAmt != "" {
		amtTicks, err := fixed.ParseDecimal(row.TotCcldAmt)
		if err != nil {
			return 0, fixed.Qty{}, fmt.Errorf("kis ccld order %s tot_ccld_amt %q: %w", acc.odno, row.TotCcldAmt, err)
		}
		amtNot, err := fixed.NewNotional(amtTicks)
		if err != nil {
			return 0, fixed.Qty{}, fmt.Errorf("kis ccld order %s tot_ccld_amt %q: %w", acc.odno, row.TotCcldAmt, err)
		}
		if amtNot.Ticks() > 0 && (rowTotTicks > acc.bestTotForAmt || (rowTotTicks == acc.bestTotForAmt && amtNot.Ticks() > acc.maxTotCcldAmtTicks)) {
			acc.bestTotForAmt = rowTotTicks
			acc.maxTotCcldAmtTicks = amtNot.Ticks()
		}
	}
	rowFillQty, err := applyCcldRowFillQty(acc, row.CcldQty, isDupRow)
	if err != nil {
		return 0, fixed.Qty{}, err
	}
	if err := applyCcldRemainingQty(acc, row.RmnQty, rowOrdTicks); err != nil {
		return 0, fixed.Qty{}, err
	}
	if row.CnclYn == "Y" {
		acc.isCanceled = true
	}
	return rowTotTicks, rowFillQty, nil
}

func applyCcldRowFillQty(acc *ccldOrderAccumulator, raw string, isDupRow bool) (fixed.Qty, error) {
	if raw == "" {
		return fixed.Qty{}, nil
	}
	cq, err := parseKISQty(raw)
	if err != nil {
		return fixed.Qty{}, fmt.Errorf("kis ccld order %s ccld_qty %q: %w", acc.odno, raw, err)
	}
	sumTicks, err := fixed.CheckedAdd(acc.sumCcldTicks, cq.Ticks())
	if err != nil {
		return fixed.Qty{}, err
	}
	acc.sumCcldTicks = sumTicks
	if !isDupRow {
		dSum, err := fixed.CheckedAdd(acc.dedupSumCcldTicks, cq.Ticks())
		if err != nil {
			return fixed.Qty{}, err
		}
		acc.dedupSumCcldTicks = dSum
	}
	return cq, nil
}

func applyCcldRemainingQty(acc *ccldOrderAccumulator, raw string, rowOrdTicks int64) error {
	if raw == "" {
		return nil
	}
	rmnQty, err := parseKISQty(raw)
	if err != nil {
		return fmt.Errorf("kis ccld order %s rmn_qty %q: %w", acc.odno, raw, err)
	}
	if rowOrdTicks > 0 && rmnQty.Ticks() > rowOrdTicks {
		return fmt.Errorf("%w: inconsistent ccld quantities ord=%d rmn=%d", execution.ErrPayloadInvalid, rowOrdTicks, rmnQty.Ticks())
	}
	if !acc.hasRmnQty || rmnQty.Ticks() < acc.minRmnTicks {
		acc.minRmnTicks = rmnQty.Ticks()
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
		rowTotTicks, rowFillQty, err := applyCcldQuantities(acc, row, isDupRow)
		if err != nil {
			return nil, err
		}
		pctx := ccldPriceContext{totTicks: rowTotTicks, fillQty: rowFillQty, isDupRow: isDupRow}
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
