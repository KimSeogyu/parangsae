package opendart

import (
	"fmt"
	"sort"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/event"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

const (
	TimeSourceEstimatedEOD1800KST = "estimated_eod_1800_kst"
	TimeSourceObservedLive        = "observed_live"
)

type RawDisclosure struct {
	Item        ListItem
	PlainText   string
	Supersedes  string
	AvailableTs timeline.AvailableTs
	EventTs     timeline.EventTs
	TimeSource  string
}

func ExtractParentRceptNo(plainText, selfRceptNo string) string {
	return event.ExtractParentRceptNo(plainText, selfRceptNo)
}

type filingRole uint8

const (
	roleInitial filingRole = iota + 1
	roleAmendment
	roleTerminal
	roleTerminalAmendment
)

type indexedDisclosure struct {
	disc      RawDisclosure
	rceptDate timeline.Date
	submitted timeline.Date
}

func prepareIndexedDisclosures(items []RawDisclosure) ([]indexedDisclosure, error) {
	work := make([]indexedDisclosure, len(items))
	for i, d := range items {
		rceptNo := strings.TrimSpace(d.Item.RceptNo)
		if err := ValidateRceptNo(rceptNo); err != nil {
			return nil, err
		}
		d.Item.RceptNo = rceptNo
		dt, err := parseRceptDate(rceptNo, d.Item.RceptDt)
		if err != nil {
			return nil, fmt.Errorf("opendart amend %s: %w", rceptNo, err)
		}
		submitted, err := timeline.ParseDate(rceptNo[:8])
		if err != nil {
			return nil, fmt.Errorf("opendart amend %s: submission date: %w", rceptNo, err)
		}
		if d.Item.RceptDt == "" {
			d.Item.RceptDt = dt.Compact()
		}
		work[i] = indexedDisclosure{disc: d, rceptDate: dt, submitted: submitted}
	}
	sort.Slice(work, func(i, j int) bool {
		if work[i].rceptDate.Int() != work[j].rceptDate.Int() {
			return work[i].rceptDate.Int() < work[j].rceptDate.Int()
		}
		return work[i].disc.Item.RceptNo < work[j].disc.Item.RceptNo
	})
	return work, nil
}

func buildChainOwners(work []indexedDisclosure) (map[string]chainOwner, error) {
	owners := make(map[string]chainOwner, len(work))
	for i := range work {
		rceptNo := work[i].disc.Item.RceptNo
		if i > 0 && work[i-1].disc.Item.RceptNo == rceptNo {
			return nil, fmt.Errorf("opendart amend: duplicate rcept_no %s", rceptNo)
		}
		fam, _ := classifyDisclosureFamilyAndRole(work[i].disc.Item.ReportNm, work[i].disc.PlainText)
		owners[rceptNo] = chainOwner{
			key:         makeChainGroupKey(work[i].disc.Item, fam),
			joint:       isJointFilerName(work[i].disc.Item.FlrNm),
			compactText: stripInlineSpaces(work[i].disc.PlainText),
		}
	}
	return owners, nil
}

func resolveEstimatedTimestamps(d *RawDisclosure, dt timeline.Date) error {
	if d.EventTs.Micros() > 0 && d.EventTs.Micros() < dt.KSTDayStartMicros() {
		return fmt.Errorf("opendart amend %s: event_ts precedes filing date %s: %w", d.Item.RceptNo, dt.ISO(), timeline.ErrAcausalTimestamp)
	}
	eod := dt.KSTMarketOpenMicros() + 9*3600*1_000_000
	d.AvailableTs = timeline.NewAvailableTs(eod)
	if d.EventTs.Micros() <= 0 || d.EventTs.Micros() > d.AvailableTs.Micros() {
		d.EventTs = timeline.NewEventTs(eod)
	}
	if d.TimeSource == "" {
		d.TimeSource = TimeSourceEstimatedEOD1800KST
	}
	return nil
}

func resolveObservedTimestamps(d *RawDisclosure, dt timeline.Date) error {
	if d.AvailableTs.Micros() < dt.KSTDayStartMicros() {
		return fmt.Errorf("opendart amend %s: available_ts precedes filing date %s: %w", d.Item.RceptNo, dt.ISO(), timeline.ErrAcausalTimestamp)
	}
	if d.EventTs.Micros() <= 0 {
		ev := d.AvailableTs.Micros()
		if closeUs := dt.KSTMarketCloseMicros(); closeUs < ev {
			ev = closeUs
		}
		d.EventTs = timeline.NewEventTs(ev)
	} else if d.EventTs.Micros() < dt.KSTDayStartMicros() {
		return fmt.Errorf("opendart amend %s: event_ts precedes filing date %s: %w", d.Item.RceptNo, dt.ISO(), timeline.ErrAcausalTimestamp)
	}
	if d.EventTs.Micros() > d.AvailableTs.Micros() {
		return fmt.Errorf("opendart amend %s: %w", d.Item.RceptNo, timeline.ErrAcausalTimestamp)
	}
	if d.TimeSource == "" {
		d.TimeSource = TimeSourceObservedLive
	}
	return nil
}

func resolveDisclosureTimestamps(d *RawDisclosure, dt timeline.Date) error {
	if d.AvailableTs.Micros() <= 0 {
		return resolveEstimatedTimestamps(d, dt)
	}
	return resolveObservedTimestamps(d, dt)
}

type chainLinkContext struct {
	owners  map[string]chainOwner
	chains  map[chainGroupKey][]*amendmentChain
	chainOf map[string]*amendmentChain
	fam     event.Family
	role    filingRole
	gk      chainGroupKey
	joint   bool
	order   int
}

func validateExplicitSupersede(d RawDisclosure, lc chainLinkContext) error {
	if err := ValidateRceptNo(d.Supersedes); err != nil {
		return err
	}
	if d.Supersedes >= d.Item.RceptNo {
		return fmt.Errorf("opendart amend %s: supersedes %s must precede self", d.Item.RceptNo, d.Supersedes)
	}
	parentOwner, parentInItems := lc.owners[d.Supersedes]
	if !parentInItems {
		return fmt.Errorf("opendart amend %s: orphan supersedes %s not present in batch", d.Item.RceptNo, d.Supersedes)
	}
	if lc.gk.corp == "" || parentOwner.key.corp != lc.gk.corp {
		return fmt.Errorf("opendart amend %s: cross-corp supersedes %s (%s vs %s)", d.Item.RceptNo, d.Supersedes, lc.gk.corp, parentOwner.key.corp)
	}
	if parentOwner.key.family != lc.gk.family {
		return fmt.Errorf("opendart amend %s: cross-family supersedes %s (%s vs %s)", d.Item.RceptNo, d.Supersedes, lc.gk.family, parentOwner.key.family)
	}
	chk := filerCompatCheck{
		fam:         lc.fam,
		parentOwner: parentOwner,
		childKey:    lc.gk,
		childJoint:  lc.joint,
		childText:   d.PlainText,
	}
	if !filersCompatibleForSupersede(chk) {
		return fmt.Errorf("opendart amend %s: cross-filer supersedes %s (%s vs %s)", d.Item.RceptNo, d.Supersedes, lc.gk.filer, parentOwner.key.filer)
	}
	return nil
}

func isExplicitParentMatch(d RawDisclosure, parent string, lc chainLinkContext) bool {
	if parent == "" || parent >= d.Item.RceptNo {
		return false
	}
	parentOwner, parentInItems := lc.owners[parent]
	if !parentInItems || parentOwner.key.corp != lc.gk.corp || parentOwner.key.family != lc.gk.family || parentOwner.key.reportType != lc.gk.reportType {
		return false
	}
	return filersCompatibleForSupersede(filerCompatCheck{
		fam:         lc.fam,
		parentOwner: parentOwner,
		childKey:    lc.gk,
		childJoint:  lc.joint,
		childText:   d.PlainText,
	})
}

func linkParentChain(d *RawDisclosure, lc chainLinkContext, cand chainCandidate) *amendmentChain {
	if lc.role == roleInitial {
		return nil
	}
	parent := ExtractParentRceptNo(d.PlainText, d.Item.RceptNo)
	if isExplicitParentMatch(*d, parent, lc) {
		d.Supersedes = parent
		if lc.owners[parent].key != lc.gk {
			return nil
		}
		return lc.chainOf[parent]
	}
	c := selectParentChain(lc.chains[lc.gk], cand)
	if c != nil {
		d.Supersedes = c.head
	}
	return c
}

func (lc chainLinkContext) openChain(cand chainCandidate) *amendmentChain {
	chain := &amendmentChain{original: cand.originalFilingWindow()}
	lc.chains[lc.gk] = append(lc.chains[lc.gk], chain)
	return chain
}

func resolveImplicitSupersede(d *RawDisclosure, w indexedDisclosure, lc chainLinkContext) {
	claimed, current := filingOffering(lc.gk, d.PlainText)
	cand := chainCandidate{
		fam:       lc.fam,
		role:      lc.role,
		rceptNo:   d.Item.RceptNo,
		filed:     w.rceptDate,
		submitted: w.submitted,
		text:      d.PlainText,
		claimed:   claimed,
		order:     lc.order,
	}
	chain := linkParentChain(d, lc, cand)
	if chain == nil {
		chain = lc.openChain(cand)
	}
	chain.extend(cand, current)
	lc.chainOf[cand.rceptNo] = chain
}

func LinkAmendmentChains(items []RawDisclosure) ([]RawDisclosure, error) {
	work, err := prepareIndexedDisclosures(items)
	if err != nil {
		return nil, err
	}
	owners, err := buildChainOwners(work)
	if err != nil {
		return nil, err
	}
	chains := make(map[chainGroupKey][]*amendmentChain)
	chainOf := make(map[string]*amendmentChain, len(work))
	out := make([]RawDisclosure, len(work))
	for i, w := range work {
		d := w.disc
		if err := resolveDisclosureTimestamps(&d, w.rceptDate); err != nil {
			return nil, err
		}
		fam, role := classifyDisclosureFamilyAndRole(d.Item.ReportNm, d.PlainText)
		lc := chainLinkContext{
			owners:  owners,
			chains:  chains,
			chainOf: chainOf,
			fam:     fam,
			role:    role,
			gk:      makeChainGroupKey(d.Item, fam),
			joint:   isJointFilerName(d.Item.FlrNm),
			order:   i,
		}
		if d.Supersedes != "" {
			if err := validateExplicitSupersede(d, lc); err != nil {
				return nil, err
			}
		} else if role != 0 && lc.gk.corp != "" {
			resolveImplicitSupersede(&d, w, lc)
		}
		if d.Supersedes != "" && d.Supersedes >= d.Item.RceptNo {
			return nil, fmt.Errorf("opendart amend %s: invalid supersedes %s", d.Item.RceptNo, d.Supersedes)
		}
		out[i] = d
	}
	return out, nil
}
