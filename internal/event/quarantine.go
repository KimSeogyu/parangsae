package event

import (
	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type QuarantinedDisclosure struct {
	Family       Family `json:"family"`
	RceptNo      string `json:"rcept_no"`
	UnreadFields string `json:"unread_fields"`
}

func (d ParsedDisclosure) StreamPayload() any {
	if d.Unread == "" {
		return d.Detail
	}
	return QuarantinedDisclosure{Family: d.Family, RceptNo: d.RceptNo, UnreadFields: d.Unread}
}

func QuarantinedIn(s *timeline.Stream) []QuarantinedDisclosure {
	last, ok := s.LastAvailable()
	if !ok {
		return nil
	}
	var quarantined []QuarantinedDisclosure
	cur := s.Cursor()
	end := timeline.NewDecisionTime(last.Micros())
	for fact, more := cur.NextAt(end); more; fact, more = cur.NextAt(end) {
		rec, isDisclosure := fact.Value().Payload.(pit.DisclosureRecord)
		if !isDisclosure {
			continue
		}
		if q, isQuarantined := rec.Payload.(QuarantinedDisclosure); isQuarantined {
			quarantined = append(quarantined, q)
		}
	}
	return quarantined
}
