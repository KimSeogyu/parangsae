package event

import (
	"sort"
	"strings"
)

type QuarantinedDisclosure struct {
	Family       Family   `json:"family"`
	RceptNo      string   `json:"rcept_no"`
	UnreadFields []string `json:"unread_fields"`
}

func (q QuarantinedDisclosure) DisclosureFamily() Family { return q.Family }

func parseUnreadFields(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if t := strings.TrimSpace(p); t != "" {
			out = append(out, t)
		}
	}
	if len(out) == 0 {
		return nil
	}
	sort.Strings(out)
	n := 0
	for _, s := range out {
		if n == 0 || out[n-1] != s {
			out[n] = s
			n++
		}
	}
	return out[:n]
}

func (d ParsedDisclosure) StreamPayload() DisclosureDetail {
	fields := parseUnreadFields(d.Unread)
	if len(fields) == 0 {
		return d.Detail
	}
	return QuarantinedDisclosure{
		Family:       d.Family,
		RceptNo:      d.RceptNo,
		UnreadFields: fields,
	}
}
