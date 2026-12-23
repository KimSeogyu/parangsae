package main

import (
	"errors"
	"fmt"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/ingest/opendart"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type liveFilingSnapshot struct {
	Item      opendart.ListItem `json:"item"`
	SeenUs    int64             `json:"seen_us"`
	CheckedUs int64             `json:"checked_us,omitempty"`
	Parent    string            `json:"parent,omitempty"`
	Status    liveFilingStatus  `json:"status"`
}

type liveAppliedFillSnapshot struct {
	QtyTicks       int64 `json:"qty_ticks"`
	NotionalTicks  int64 `json:"notional_ticks"`
	CostSlackTicks int64 `json:"cost_slack_ticks"`
}

func encodeListWatermark(wm timeline.Date) string {
	if wm.IsZero() {
		return ""
	}
	return wm.Compact()
}

func encodeFilings(src map[string]liveFiling) map[string]liveFilingSnapshot {
	if len(src) == 0 {
		return nil
	}
	out := make(map[string]liveFilingSnapshot, len(src))
	for rc, f := range src {
		out[rc] = liveFilingSnapshot{Item: f.item, SeenUs: f.seenUs, CheckedUs: f.checkedUs, Parent: f.parent, Status: f.status}
	}
	return out
}

func encodeAppliedFills(src map[string]liveAppliedFill) map[string]liveAppliedFillSnapshot {
	out := make(map[string]liveAppliedFillSnapshot, len(src))
	for cid, af := range src {
		out[cid] = liveAppliedFillSnapshot{QtyTicks: af.qtyTicks, NotionalTicks: af.notionalTicks, CostSlackTicks: af.costSlackTicks}
	}
	return out
}

func decodeListWatermark(raw string) (timeline.Date, error) {
	if raw == "" {
		return timeline.Date{}, nil
	}
	wm, err := timeline.ParseDate(raw)
	if err != nil {
		return timeline.Date{}, fmt.Errorf("decode ledger snapshot: invalid list_watermark %q: %w", raw, err)
	}
	return wm, nil
}

func validateFilingSnapshot(rc string, fs liveFilingSnapshot) error {
	if opendart.ValidateRceptNo(rc) != nil || fs.Item.RceptNo != rc {
		return fmt.Errorf("decode ledger snapshot: invalid filing key %q", rc)
	}
	if opendart.ValidateKRXSymbol(fs.Item.StockCode) != nil {
		return fmt.Errorf("decode ledger snapshot: invalid filing stock code on %s", rc)
	}
	if fs.SeenUs <= 0 {
		return fmt.Errorf("decode ledger snapshot: non-positive filing seen_us on %s", rc)
	}
	if fs.Parent != "" && (opendart.ValidateRceptNo(fs.Parent) != nil || fs.Parent >= rc) {
		return fmt.Errorf("decode ledger snapshot: filing %s has invalid parent %q", rc, fs.Parent)
	}
	return validateFilingStatus(rc, fs)
}

func validateFilingStatus(rc string, fs liveFilingSnapshot) error {
	switch fs.Status {
	case liveFilingAwaitingDocument:
		if fs.CheckedUs < fs.SeenUs {
			return fmt.Errorf("decode ledger snapshot: filing %s awaits its document but was checked at %d, before it was seen at %d", rc, fs.CheckedUs, fs.SeenUs)
		}
		return nil
	case liveFilingActive, liveFilingDone, liveFilingNoDocument:
		if fs.CheckedUs != 0 {
			return fmt.Errorf("decode ledger snapshot: filing %s with status %q has a document check time", rc, fs.Status)
		}
		return nil
	default:
		return fmt.Errorf("decode ledger snapshot: filing %s has invalid status %q", rc, fs.Status)
	}
}

func decodeFilings(src map[string]liveFilingSnapshot) (map[string]liveFiling, error) {
	out := make(map[string]liveFiling, len(src))
	for rc, fs := range src {
		if err := validateFilingSnapshot(rc, fs); err != nil {
			return nil, err
		}
		out[rc] = liveFiling{item: fs.Item, seenUs: fs.SeenUs, checkedUs: fs.CheckedUs, parent: fs.Parent, status: fs.Status}
	}
	return out, nil
}

func decodeStrategyBinding(raw string) (string, error) {
	if raw != strings.TrimSpace(raw) {
		return "", fmt.Errorf("decode ledger snapshot: invalid strategy binding %q", raw)
	}
	return raw, nil
}

func decodeAppliedFills(src map[string]liveAppliedFillSnapshot) (map[string]liveAppliedFill, error) {
	if src == nil {
		return nil, errors.New("decode ledger snapshot: missing applied_fills watermark; re-bootstrap the ledger snapshot from the broker")
	}
	out := make(map[string]liveAppliedFill, len(src))
	for cid, af := range src {
		if cid == "" || cid != strings.TrimSpace(cid) {
			return nil, fmt.Errorf("decode ledger snapshot: invalid applied_fills client order id %q", cid)
		}
		if af.QtyTicks <= 0 || af.NotionalTicks <= 0 {
			return nil, fmt.Errorf("decode ledger snapshot: non-positive applied fill on %s", cid)
		}
		if af.CostSlackTicks < 0 {
			return nil, fmt.Errorf("decode ledger snapshot: negative whole-won cost slack on %s", cid)
		}
		out[cid] = liveAppliedFill{qtyTicks: af.QtyTicks, notionalTicks: af.NotionalTicks, costSlackTicks: af.CostSlackTicks}
	}
	return out, nil
}

func decodeBookedLoss(src map[string]int64) (map[string]int64, error) {
	if src == nil {
		return nil, errors.New("decode ledger snapshot: missing booked_loss_ticks watermark; re-bootstrap the ledger snapshot from the broker")
	}
	for day, ticks := range src {
		if dt, err := timeline.ParseDate(day); err != nil || dt.ISO() != day || ticks <= 0 {
			return nil, fmt.Errorf("decode ledger snapshot: invalid booked_loss_ticks entry %q=%d", day, ticks)
		}
	}
	return src, nil
}

func decodeRestartState(st *liveRuntimeState, sSnap liveStrategyStateSnapshot) error {
	var err error
	if st.listWatermark, err = decodeListWatermark(sSnap.ListWatermark); err != nil {
		return err
	}
	if st.filings, err = decodeFilings(sSnap.Filings); err != nil {
		return err
	}
	if st.strategy, err = decodeStrategyBinding(sSnap.Strategy); err != nil {
		return err
	}
	if st.venue, err = parseLiveVenue(sSnap.Venue); err != nil {
		return fmt.Errorf("decode ledger snapshot: %w", err)
	}
	st.adapter, err = decodeLiveAdapterState(sSnap.Adapter)
	return err
}
