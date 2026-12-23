package main

import (
	"context"
	"sort"
	"time"

	"github.com/KimSeogyu/parangsae/internal/ingest/opendart"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

const (
	liveDocumentWaitSessions     = 5
	liveDocumentChecksPerPoll    = 5
	liveDocumentMinCheckInterval = time.Minute
	liveDocumentMaxCheckInterval = time.Hour
)

func (f liveFiling) hasDocument() bool {
	return f.status == liveFilingActive || f.status == liveFilingDone
}

func (f liveFiling) documentCheckDue(nowUs int64) bool {
	waited := time.Duration(f.checkedUs-f.seenUs) * time.Microsecond
	interval := min(max(waited/4, liveDocumentMinCheckInterval), liveDocumentMaxCheckInterval)
	return time.Duration(nowUs-f.checkedUs)*time.Microsecond >= interval &&
		time.Duration(nowUs-f.failedCheckUs)*time.Microsecond >= liveDocumentMinCheckInterval
}

func (f liveFiling) lastDocumentRequestUs() int64 {
	return max(f.checkedUs, f.failedCheckUs)
}

func (f liveFiling) documentWaitIsOver(nowUs int64) bool {
	waitFrom := timeline.DateFromKSTMicros(timeline.UtcMicros(f.seenUs))
	if filed, err := parseFilingDate(f.item); err == nil && filed.Before(waitFrom) {
		waitFrom = filed
	}
	today := timeline.DateFromKSTMicros(timeline.UtcMicros(nowUs))
	return today.After(instrument.AddKRXTradingDays(waitFrom, liveDocumentWaitSessions))
}

func (st *liveRuntimeState) firstSeenUs(rceptNo string, nowUs int64) int64 {
	if f, booked := st.filings[rceptNo]; booked {
		return f.seenUs
	}
	return nowUs
}

func (r *liveRunner) awaitDocument(item opendart.ListItem, nowUs int64) {
	f := r.state.filings[item.RceptNo]
	f.item, f.seenUs = item, r.state.firstSeenUs(item.RceptNo, nowUs)
	if f.documentWaitIsOver(nowUs) {
		f.status, f.checkedUs = liveFilingNoDocument, 0
		r.logger.Warn("giving up on opendart filing that never got an xml document", "rcept_no", item.RceptNo, "report_nm", item.ReportNm, "waited_sessions", liveDocumentWaitSessions)
	} else {
		f.status, f.checkedUs = liveFilingAwaitingDocument, nowUs
		r.logger.Info("deferring opendart filing without xml document yet", "rcept_no", item.RceptNo, "report_nm", item.ReportNm)
	}
	r.state.filings[item.RceptNo] = f
}

func (st *liveRuntimeState) dueDocumentChecks(nowUs int64) []liveFiling {
	var due []liveFiling
	for _, f := range st.filings {
		if f.status == liveFilingAwaitingDocument && f.documentCheckDue(nowUs) {
			due = append(due, f)
		}
	}
	sort.Slice(due, func(i, j int) bool {
		if a, b := due[i].lastDocumentRequestUs(), due[j].lastDocumentRequestUs(); a != b {
			return a < b
		}
		return due[i].item.RceptNo < due[j].item.RceptNo
	})
	return due[:min(len(due), liveDocumentChecksPerPoll)]
}

func (pc *pollCycle) documentCheckContext() (context.Context, context.CancelFunc) {
	pollEnd, bounded := pc.ctx.Deadline()
	if !bounded {
		return context.WithCancel(pc.ctx)
	}
	return context.WithTimeout(pc.ctx, time.Until(pollEnd)/2)
}

func (r *liveRunner) checkAwaitedDocuments(pc *pollCycle) {
	ctx, cancel := pc.documentCheckContext()
	defer cancel()
	nowUs := int64(pc.nowUs)
	for _, f := range r.state.dueDocumentChecks(nowUs) {
		if ctx.Err() != nil {
			return
		}
		b := &liveCorpBooking{ctx: ctx, corp: liveLineageCorp(f.item), seenUs: nowUs, texts: pc.texts}
		if !r.bookCorpFilings(b, []opendart.ListItem{f.item}) {
			f.failedCheckUs = nowUs
			r.state.filings[f.item.RceptNo] = f
			pc.pollFailed = true
			continue
		}
		pc.stateDirty = true
	}
}
