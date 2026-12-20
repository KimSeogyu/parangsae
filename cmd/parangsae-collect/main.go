package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"parangsae/internal/broker/kis"
	"parangsae/internal/execution"
	"parangsae/internal/forward"
	"parangsae/internal/ingest/fchart"
	"parangsae/internal/ingest/opendart"
	"parangsae/internal/instrument"
	"parangsae/internal/secrets"
	"parangsae/internal/timeline"
)

type credReport struct {
	SearchedFiles      []string              `json:"searched_files"`
	LoadedFiles        []string              `json:"loaded_files"`
	PermissionWarnings []string              `json:"permission_warnings,omitempty"`
	OpenDART           []secrets.FieldStatus `json:"opendart"`
	KISPaper           []secrets.FieldStatus `json:"kis_paper"`
	KISLive            []secrets.FieldStatus `json:"kis_live"`
}

func buildCredReport(store *secrets.Store) credReport {
	return credReport{
		SearchedFiles:      store.SearchedPaths(),
		LoadedFiles:        store.LoadedPaths(),
		PermissionWarnings: store.PermissionWarnings(),
		OpenDART:           opendart.CredentialStatus(store),
		KISPaper:           kis.CredentialStatus(store, execution.ModePaper),
		KISLive:            kis.CredentialStatus(store, execution.ModeLive),
	}
}

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	bgn := flag.String("from", "20150101", "start date YYYYMMDD")
	end := flag.String("to", "20241231", "end date YYYYMMDD")
	detailTy := flag.String("detail-ty", "D004", "OpenDART detail type (D004 tender, B001 rights)")
	symbolsCSV := flag.String("symbols", "", "comma-separated 6-digit KRX symbols for price collection")
	outDir := flag.String("out-dir", "./data/kr_events", "output cache directory")
	useKIS := flag.Bool("kis", false, "collect dual Raw+Adj daily OHLCV via KIS OpenAPI")
	useFChart := flag.Bool("fchart", false, "collect delisted-inclusive adjusted daily OHLCV via Naver fchart")
	allowHoldout := flag.Bool("allow-holdout", false, "explicitly allow collecting dates after 20241231")
	checkCreds := flag.Bool("check-creds", false, "print safe non-secret credential presence diagnostics and exit")
	flag.Parse()

	if *checkCreds {
		report := buildCredReport(secrets.Load())
		raw, err := json.MarshalIndent(report, "", "  ")
		if err != nil {
			logger.Error("marshal credential diagnostics failed", "err", err)
			os.Exit(1)
		}
		fmt.Println(string(raw))
		return
	}

	endDate, err := timeline.ParseDate(*end)
	if err != nil {
		logger.Error("invalid --to date", "err", err)
		os.Exit(2)
	}
	holdoutCutoff := timeline.MakeDate(2024, time.December, 31)
	if !*allowHoldout && endDate.After(holdoutCutoff) {
		logger.Error("refusing holdout collection without --allow-holdout", "to", *end)
		os.Exit(2)
	}
	bgnDate, err := timeline.ParseDate(*bgn)
	if err != nil {
		logger.Error("invalid --from date", "err", err)
		os.Exit(2)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	if *detailTy != "" && *symbolsCSV == "" {
		key, err := opendart.LoadKey()
		if err != nil {
			logger.Error("load opendart key failed", "err", err)
			os.Exit(1)
		}
		client := opendart.New(key, "")
		var all []opendart.ListItem
		for page := 1; ; page++ {
			resp, err := client.FetchListPage(ctx, bgnDate.Compact(), endDate.Compact(), *detailTy, page)
			if err != nil {
				logger.Error("opendart list fetch failed", "page", page, "err", err)
				os.Exit(1)
			}
			all = append(all, resp.List...)
			if page >= resp.TotalPage || len(resp.List) == 0 {
				break
			}
		}
		raw, _ := json.MarshalIndent(all, "", "  ")
		outPath := filepath.Join(*outDir, fmt.Sprintf("dart_%s_%s_%s.json", strings.ToLower(*detailTy), bgnDate.Compact(), endDate.Compact()))
		if err := forward.WriteFileAtomic(outPath, raw, 0o600); err != nil {
			logger.Error("write dart list failed", "err", err)
			os.Exit(1)
		}
		logger.Info("opendart list collected", "detail_ty", *detailTy, "count", len(all), "path", outPath)
	}

	if *symbolsCSV != "" {
		syms := strings.Split(*symbolsCSV, ",")
		if *useKIS {
			cfg, err := kis.LoadConfigFromEnv(execution.ModePaper)
			if err != nil {
				logger.Error("load kis config failed", "err", err)
				os.Exit(1)
			}
			kc, err := kis.NewClient(cfg)
			if err != nil {
				logger.Error("init kis client failed", "err", err)
				os.Exit(1)
			}
			for _, sym := range syms {
				s := strings.TrimSpace(sym)
				if s == "" {
					continue
				}
				bars, err := kc.FetchDailyDualOHLCV(ctx, s, instrument.MarketKRXKOSPI, bgnDate, endDate)
				if err != nil {
					logger.Error("kis dual fetch failed", "symbol", s, "err", err)
					continue
				}
				raw, _ := json.Marshal(bars)
				p := filepath.Join(*outDir, "kis_dual", s+".json")
				if err := forward.WriteFileAtomic(p, raw, 0o600); err != nil {
					logger.Error("write kis dual failed", "symbol", s, "err", err)
					os.Exit(1)
				}
				logger.Info("kis dual bars saved", "symbol", s, "bars", len(bars))
			}
		}
		if *useFChart {
			fc := fchart.New("")
			for _, sym := range syms {
				s := strings.TrimSpace(sym)
				if s == "" {
					continue
				}
				bars, err := fc.FetchDailyAdjusted(ctx, s, instrument.MarketKRXKOSPI, 4000, endDate)
				if err != nil {
					logger.Error("fchart fetch failed", "symbol", s, "err", err)
					continue
				}
				raw, _ := json.Marshal(bars)
				p := filepath.Join(*outDir, "fchart", s+".json")
				if err := forward.WriteFileAtomic(p, raw, 0o600); err != nil {
					logger.Error("write fchart failed", "symbol", s, "err", err)
					os.Exit(1)
				}
				logger.Info("fchart bars saved", "symbol", s, "bars", len(bars))
			}
		}
	}
}
