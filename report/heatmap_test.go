package report

import (
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/court"
	"github.com/KimSeogyu/parangsae/engine"
	"github.com/KimSeogyu/parangsae/fixed"
	intengine "github.com/KimSeogyu/parangsae/internal/engine"
	"github.com/KimSeogyu/parangsae/timeline"
)

func TestTearsheetMonthlyHeatmapColoursGainsAndLosses(t *testing.T) {
	point := func(month time.Month, equity int64) engine.EquityPoint {
		return engine.EquityPoint{
			Date:   timeline.MakeDate(2024, month, 28),
			Equity: fixed.NewCash(equity * fixed.Scale),
		}
	}
	res := &intengine.RunResult{EquityCurve: []engine.EquityPoint{
		point(time.January, 1000),
		point(time.February, 1100),
		point(time.March, 990),
	}}

	raw, err := RenderInternalHTML(court.Verdict{}, res, nil)
	if err != nil {
		t.Fatal(err)
	}
	html := string(raw)
	if strings.Contains(html, "ZgotmplZ") {
		t.Error("tearsheet contains values blocked by html/template")
	}
	for name, want := range map[string]string{
		"flat month":  `<td style="background:#f1f5f9;color:#334155">0.0%</td>`,
		"gain month":  `<td style="background:#065f46;color:#ffffff;font-weight:600">&#43;10.0%</td>`,
		"loss month":  `<td style="background:#991b1b;color:#ffffff;font-weight:600">-10.0%</td>`,
		"empty month": `<td style="background:#f8fafc;color:#94a3b8">-</td>`,
		"year total":  `<td style="background:#fef2f2;color:#991b1b">-1.0%</td>`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("%s: tearsheet missing %s", name, want)
		}
	}
}
