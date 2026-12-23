package main

import (
	"strings"

	"github.com/KimSeogyu/parangsae/internal/ingest/opendart"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

const liveMaxListPages = 50

type liveListChunk struct {
	detailTy string
	from     timeline.Date
	to       timeline.Date
}

func (r *liveRunner) listStart(today timeline.Date) timeline.Date {
	wm := r.state.listWatermark
	if wm.IsZero() {
		from := today.AddDays(-liveListChunkDays)
		r.logger.Info("no list watermark yet; listing filings back to the start of the lookback", "from", from.ISO(), "to", today.ISO())
		return from
	}
	if wm.Before(today) {
		return wm
	}
	return today
}

func latestListedDate(items []opendart.ListItem) timeline.Date {
	var latest timeline.Date
	for _, item := range items {
		if dt, err := timeline.ParseDate(strings.TrimSpace(item.RceptDt)); err == nil && dt.After(latest) {
			latest = dt
		}
	}
	return latest
}

func (r *liveRunner) acceptsCappedLookback(chunk liveListChunk, lastPage []opendart.ListItem) bool {
	cutAt := latestListedDate(lastPage)
	if !r.state.listWatermark.IsZero() || cutAt.IsZero() || !cutAt.Before(chunk.to) {
		return false
	}
	r.logger.Warn("first-start lookback cut at the page cap; older filings stay unlisted", "detail_ty", chunk.detailTy, "fully_listed_from", cutAt.AddDays(1).ISO(), "wanted_from", chunk.from.ISO())
	return true
}

func (r *liveRunner) listFilingsSinceWatermark(pc *pollCycle) ([]opendart.ListItem, bool) {
	dts := r.detailTypes
	if len(dts) == 0 {
		dts = []string{""}
	}
	listFrom := r.listStart(pc.todayDate)
	complete := true
	var listed []opendart.ListItem
	batchSeen := make(map[string]bool)
	for _, dtTy := range dts {
		for chunkFrom := listFrom; !chunkFrom.After(pc.todayDate); {
			chunkTo := chunkFrom.AddDays(liveListChunkDays)
			if chunkTo.After(pc.todayDate) {
				chunkTo = pc.todayDate
			}
			items, ok := r.listChunk(pc, liveListChunk{detailTy: dtTy, from: chunkFrom, to: chunkTo}, batchSeen)
			listed = append(listed, items...)
			complete = complete && ok
			chunkFrom = chunkTo.AddDays(1)
		}
	}
	return listed, complete
}

func (r *liveRunner) listChunk(pc *pollCycle, chunk liveListChunk, batchSeen map[string]bool) ([]opendart.ListItem, bool) {
	var out []opendart.ListItem
	complete := true
	for page := 1; page <= liveMaxListPages; page++ {
		resp, err := r.dart.FetchListPage(pc.ctx, opendart.ListPageRequest{
			BgnDe: chunk.from.Compact(), EndDe: chunk.to.Compact(), DetailTy: chunk.detailTy, Page: page,
		})
		if err != nil {
			r.logger.Error("opendart list poll failed", "detail_ty", chunk.detailTy, "bgn_de", chunk.from.Compact(), "end_de", chunk.to.Compact(), "page", page, "err", err)
			pc.pollFailed = true
			return out, false
		}
		out = append(out, r.filterListedPage(resp.List, batchSeen, pc)...)
		if page == liveMaxListPages && resp.TotalPage > liveMaxListPages && !r.acceptsCappedLookback(chunk, resp.List) {
			r.logger.Warn("opendart list truncated at the page cap; holding the list watermark", "detail_ty", chunk.detailTy, "bgn_de", chunk.from.Compact(), "end_de", chunk.to.Compact(), "total_page", resp.TotalPage)
			complete = false
		}
		if page >= min(resp.TotalPage, liveMaxListPages) || len(resp.List) == 0 {
			break
		}
	}
	return out, complete
}

func (r *liveRunner) isNewListedFiling(rceptNo string, batchSeen map[string]bool) bool {
	if rceptNo == "" || r.state.seenRcept[rceptNo] || batchSeen[rceptNo] {
		return false
	}
	_, booked := r.state.filings[rceptNo]
	return !booked
}

func (r *liveRunner) acceptsListedFiling(item opendart.ListItem, rceptNo string) bool {
	if strings.TrimSpace(item.CorpCls) == "N" || strings.Contains(item.Rm, "넥") || !r.parser.Matches(item.ReportNm) {
		return false
	}
	if err := opendart.ValidateRceptNo(rceptNo); err != nil {
		r.logger.Error("skipping opendart filing with malformed rcept_no", "rcept_no", rceptNo, "err", err)
		return false
	}
	return true
}

func (r *liveRunner) filterListedPage(items []opendart.ListItem, batchSeen map[string]bool, pc *pollCycle) []opendart.ListItem {
	var out []opendart.ListItem
	for _, item := range items {
		rceptNo := strings.TrimSpace(item.RceptNo)
		if !r.isNewListedFiling(rceptNo, batchSeen) {
			continue
		}
		stockCode := strings.TrimSpace(item.StockCode)
		if len(stockCode) != 6 || opendart.ValidateKRXSymbol(stockCode) != nil {
			continue
		}
		if !r.acceptsListedFiling(item, rceptNo) {
			r.state.seenRcept[rceptNo] = true
			pc.stateDirty = true
			continue
		}
		item.RceptNo, item.StockCode = rceptNo, stockCode
		item.CorpCode, item.CorpName = strings.TrimSpace(item.CorpCode), strings.TrimSpace(item.CorpName)
		batchSeen[rceptNo] = true
		out = append(out, item)
	}
	return out
}

func (r *liveRunner) refreshFilingBook(pc *pollCycle) []opendart.ListItem {
	listed, listComplete := r.listFilingsSinceWatermark(pc)
	booked, bookComplete := r.bookListedFilings(pc.ctx, listed, int64(pc.nowUs), pc.texts)
	if booked {
		pc.stateDirty = true
	}
	if !bookComplete {
		pc.pollFailed = true
		listComplete = false
	}
	if listComplete && r.state.listWatermark != pc.todayDate {
		r.state.listWatermark = pc.todayDate
		pc.stateDirty = true
	}
	r.checkAwaitedDocuments(pc)
	return r.activeFilingItems(pc)
}
