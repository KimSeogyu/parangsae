package main

import (
	"context"
	"errors"
	"sort"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/ingest/opendart"
)

type liveFilingStatus string

const (
	liveFilingActive           liveFilingStatus = "active"
	liveFilingDone             liveFilingStatus = "done"
	liveFilingAwaitingDocument liveFilingStatus = "awaiting_document"
	liveFilingNoDocument       liveFilingStatus = "no_document"
)

const (
	liveListChunkDays       = 88
	liveFilingRetentionDays = 400
)

type liveFiling struct {
	item          opendart.ListItem
	seenUs        int64
	checkedUs     int64
	failedCheckUs int64
	parent        string
	status        liveFilingStatus
}

type liveCorpBooking struct {
	ctx    context.Context
	corp   string
	seenUs int64
	texts  map[string]string
	batch  []opendart.RawDisclosure
	fresh  []opendart.ListItem
	booked []string
	dirty  bool
}

func liveLineageCorp(item opendart.ListItem) string {
	if c := strings.TrimSpace(item.CorpCode); c != "" {
		return c
	}
	return strings.TrimSpace(item.StockCode)
}

func (r *liveRunner) filingText(ctx context.Context, rceptNo string, texts map[string]string) (string, error) {
	if text, ok := texts[rceptNo]; ok {
		return text, nil
	}
	zipPath, err := r.dart.FetchDocumentZipCached(ctx, rceptNo, r.cacheDir)
	if err != nil {
		return "", err
	}
	text, err := opendart.ReadZipPlainText(zipPath)
	if err != nil {
		return "", err
	}
	texts[rceptNo] = text
	return text, nil
}

func groupByLineageCorp(listed []opendart.ListItem) (map[string][]opendart.ListItem, []string) {
	byCorp := make(map[string][]opendart.ListItem)
	for _, item := range listed {
		corp := liveLineageCorp(item)
		byCorp[corp] = append(byCorp[corp], item)
	}
	corps := make([]string, 0, len(byCorp))
	for corp := range byCorp {
		corps = append(corps, corp)
	}
	sort.Strings(corps)
	return byCorp, corps
}

func (r *liveRunner) bookListedFilings(ctx context.Context, listed []opendart.ListItem, seenUs int64, texts map[string]string) (bool, bool) {
	byCorp, corps := groupByLineageCorp(listed)
	dirty := false
	complete := true
	for i, corp := range corps {
		if err := ctx.Err(); err != nil {
			r.logger.Warn("booking listed filings ran out of poll time; the rest is booked on the next polls", "booked_corps", i, "listed_corps", len(corps), "err", err)
			return dirty, false
		}
		b := &liveCorpBooking{ctx: ctx, corp: corp, seenUs: seenUs, texts: texts}
		if !r.bookCorpFilings(b, byCorp[corp]) {
			complete = false
		}
		if b.dirty {
			dirty = true
		}
	}
	return dirty, complete
}

func (r *liveRunner) readFreshCorpFilings(b *liveCorpBooking, items []opendart.ListItem) bool {
	for _, item := range items {
		text, err := r.filingText(b.ctx, item.RceptNo, b.texts)
		if errors.Is(err, opendart.ErrDocumentNotFound) {
			r.awaitDocument(item, b.seenUs)
			b.dirty = true
			continue
		}
		if err != nil {
			r.logger.Error("read opendart document for lineage failed", "rcept_no", item.RceptNo, "err", err)
			return false
		}
		b.batch = append(b.batch, opendart.RawDisclosure{Item: item, PlainText: text})
		b.fresh = append(b.fresh, item)
	}
	return true
}

func (r *liveRunner) readBookedCorpFilings(b *liveCorpBooking) bool {
	for rc, f := range r.state.filings {
		if !f.hasDocument() || liveLineageCorp(f.item) != b.corp {
			continue
		}
		text, err := r.filingText(b.ctx, rc, b.texts)
		if err != nil {
			r.logger.Error("read booked opendart document for lineage failed", "rcept_no", rc, "err", err)
			return false
		}
		b.batch = append(b.batch, opendart.RawDisclosure{Item: f.item, PlainText: text})
		b.booked = append(b.booked, rc)
	}
	return true
}

func (r *liveRunner) bookCorpFilings(b *liveCorpBooking, items []opendart.ListItem) bool {
	if !r.readFreshCorpFilings(b, items) {
		return false
	}
	if len(b.fresh) == 0 {
		return true
	}
	if !r.readBookedCorpFilings(b) {
		return false
	}
	linked, err := opendart.LinkAmendmentChains(b.batch)
	if err != nil {
		r.logger.Error("link opendart amendment chains failed; holding new filings unbooked", "corp", b.corp, "err", err)
		return false
	}
	r.applyAmendmentLinks(b, linked)
	return true
}

func (r *liveRunner) applyAmendmentLinks(b *liveCorpBooking, linked []opendart.RawDisclosure) {
	parents := make(map[string]string, len(linked))
	for _, ld := range linked {
		parents[ld.Item.RceptNo] = ld.Supersedes
	}
	before := r.state.lineagePlaces(b.booked)
	for _, item := range b.fresh {
		r.state.filings[item.RceptNo] = liveFiling{item: item, seenUs: r.state.firstSeenUs(item.RceptNo, b.seenUs), parent: parents[item.RceptNo], status: liveFilingActive}
		b.dirty = true
	}
	for _, rc := range b.booked {
		if f := r.state.filings[rc]; f.parent != parents[rc] {
			f.parent = parents[rc]
			r.state.filings[rc] = f
			b.dirty = true
		}
	}
	for _, rc := range b.booked {
		if r.state.filledRcepts[rc] && r.state.markFilled(rc) {
			b.dirty = true
		}
	}
	if r.state.reopenRelinkedFilings(before) {
		b.dirty = true
	}
}

func (r *liveRunner) activeFilingItems(pc *pollCycle) []opendart.ListItem {
	superseded := r.state.supersededFilings()
	var matched []opendart.ListItem
	for rc, f := range r.state.filings {
		if f.status != liveFilingActive || r.state.seenRcept[rc] {
			continue
		}
		if superseded[rc] {
			r.state.settleFiling(rc)
			pc.stateDirty = true
			continue
		}
		matched = append(matched, f.item)
	}
	sort.Slice(matched, func(i, j int) bool { return matched[i].RceptNo < matched[j].RceptNo })
	return matched
}
