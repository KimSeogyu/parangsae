package court

import "github.com/KimSeogyu/parangsae/internal/engine"

func DevRunOf(v Verdict) (*engine.RunResult, error) {
	if v.devRun == nil {
		return nil, ErrMissingDevRun
	}
	return v.devRun, nil
}
