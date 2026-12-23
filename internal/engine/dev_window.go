package engine

import "github.com/KimSeogyu/parangsae/internal/timeline"

type devWindow struct {
	cutoffDate timeline.Date
	krxCutUs   timeline.UtcMicros
	usCutUs    timeline.UtcMicros
}

func devWindowBefore(cutoffDate timeline.Date) devWindow {
	return devWindow{
		cutoffDate: cutoffDate,
		krxCutUs:   FactHoldoutCutoffMicros(false, cutoffDate),
		usCutUs:    FactHoldoutCutoffMicros(true, cutoffDate),
	}
}

func (w devWindow) contains(f timeline.Fact) bool {
	pDate, hasDate, isUS := FactPayloadDateAndMarket(f)
	if hasDate && !pDate.Before(w.cutoffDate) {
		return false
	}
	cutUs := w.krxCutUs
	if isUS {
		cutUs = w.usCutUs
	}
	return f.TS.Event.Micros() < cutUs && f.TS.Available.Micros() < cutUs
}

func IsDevFact(f timeline.Fact, cutoffDate timeline.Date) bool {
	return cutoffDate.IsZero() || devWindowBefore(cutoffDate).contains(f)
}
