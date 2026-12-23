package court

import (
	"strings"

	"github.com/KimSeogyu/parangsae/internal/engine"
	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func extractStreamDigestFromNotes(notes string) string {
	for _, tok := range strings.Fields(notes) {
		if len(tok) >= len(streamDigestNotePrefix) && strings.EqualFold(tok[:len(streamDigestNotePrefix)], streamDigestNotePrefix) {
			v := strings.ToLower(strings.TrimSpace(tok[len(streamDigestNotePrefix):]))
			if v != "" {
				return v
			}
		}
	}
	return ""
}

func factDateOrAvailable(f timeline.Fact) timeline.Date {
	d, hasDate, _ := engine.FactPayloadDateAndMarket(f)
	if !hasDate || d.IsZero() {
		return timeline.DateFromKSTMicros(f.TS.Available.Micros())
	}
	return d
}

func holdoutStreamDateBounds(s *timeline.Stream) (string, string) {
	if s == nil || s.Len() == 0 {
		return "", ""
	}
	lastAv, ok := s.LastAvailable()
	if !ok {
		return "", ""
	}
	var minDate, maxDate timeline.Date
	cur := s.Cursor()
	endDT := timeline.NewDecisionTime(lastAv.Micros())
	for {
		cf, hasNext := cur.NextAt(endDT)
		if !hasNext {
			break
		}
		d := factDateOrAvailable(cf.Value())
		if minDate.IsZero() || d.Before(minDate) {
			minDate = d
		}
		if maxDate.IsZero() || d.After(maxDate) {
			maxDate = d
		}
	}
	if minDate.IsZero() || maxDate.IsZero() {
		return "", ""
	}
	return minDate.ISO(), maxDate.ISO()
}

func holdoutDateRangesOverlap(aStart, aEnd, bStart, bEnd string) bool {
	if aStart == "" || aEnd == "" || bStart == "" || bEnd == "" {
		return false
	}
	return aStart <= bEnd && bStart <= aEnd
}

type holdoutUnlockQuery struct {
	hyp          string
	prereg       string
	holdoutSHA   string
	streamDigest string
	holdoutStart string
	holdFirst    string
	holdLast     string
}

func (q holdoutUnlockQuery) normalized() holdoutUnlockQuery {
	return holdoutUnlockQuery{
		hyp:          strings.TrimSpace(q.hyp),
		prereg:       strings.TrimSpace(q.prereg),
		holdoutSHA:   strings.ToLower(strings.TrimSpace(q.holdoutSHA)),
		streamDigest: strings.ToLower(strings.TrimSpace(q.streamDigest)),
		holdoutStart: strings.TrimSpace(q.holdoutStart),
		holdFirst:    strings.TrimSpace(q.holdFirst),
		holdLast:     strings.TrimSpace(q.holdLast),
	}
}

func trialMatchesHoldoutDigest(r forward.TrialRecord, q holdoutUnlockQuery) bool {
	rHold := strings.ToLower(strings.TrimSpace(r.HoldoutSHA256))
	rNoteStream := extractStreamDigestFromNotes(r.Notes)
	rStream := strings.ToLower(strings.TrimSpace(r.HoldoutStreamSHA256))
	if rStream == "" {
		rStream = rNoteStream
	}
	if q.holdoutSHA != "" && (rHold == q.holdoutSHA || rStream == q.holdoutSHA || rNoteStream == q.holdoutSHA) {
		return true
	}
	return q.streamDigest != "" && (rHold == q.streamDigest || rStream == q.streamDigest || rNoteStream == q.streamDigest)
}

func trialMatchesHoldoutUnlock(r forward.TrialRecord, q holdoutUnlockQuery) bool {
	unlocked := r.HoldoutUnlocked || strings.HasPrefix(strings.ToUpper(strings.TrimSpace(r.Status)), "HOLDOUT")
	if !unlocked {
		return false
	}
	if q.hyp != "" && strings.EqualFold(strings.TrimSpace(r.HypothesisID), q.hyp) {
		return true
	}
	if q.prereg != "" && strings.EqualFold(strings.TrimSpace(r.PreregSHA256), q.prereg) {
		return true
	}
	if trialMatchesHoldoutDigest(r, q) {
		return true
	}
	return trialMatchesHoldoutWindow(r, q)
}

func trialMatchesHoldoutWindow(r forward.TrialRecord, q holdoutUnlockQuery) bool {
	rFirst := strings.TrimSpace(r.HoldoutFirstDate)
	rLast := strings.TrimSpace(r.HoldoutLastDate)
	if holdoutDateRangesOverlap(rFirst, rLast, q.holdFirst, q.holdLast) {
		return true
	}
	rStart := strings.TrimSpace(r.HoldoutStart)
	return rStart != "" && q.holdoutStart != "" && rStart == q.holdoutStart && (rFirst == "" || q.holdFirst == "")
}

func isHoldoutAlreadyUnlocked(existing []forward.TrialRecord, q holdoutUnlockQuery) bool {
	nq := q.normalized()
	for _, r := range existing {
		if trialMatchesHoldoutUnlock(r, nq) {
			return true
		}
	}
	return false
}

func openSingleUseHoldoutSession(prereg, hyp string) (*engine.HoldoutSession, error) {
	tok, err := engine.NewHoldoutUnlockToken(prereg, hyp)
	if err != nil {
		return nil, err
	}
	return tok.OpenSession(prereg, hyp)
}
