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

func runCollect(args []string) int {
	logger := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	fs := flag.NewFlagSet("collect", flag.ContinueOnError)
	bgn := fs.String("from", "20150101", "start date YYYYMMDD")
	end := fs.String("to", "20241231", "end date YYYYMMDD")
	detailTy := fs.String("detail-ty", "D004", "OpenDART detail type (D004 tender, B001 rights)")
	symbolsCSV := fs.String("symbols", "", "comma-separated 6-digit KRX symbols for price collection")
	outDir := fs.String("out-dir", "./data/kr_events", "output cache directory")
	useKIS := fs.Bool("kis", false, "collect dual Raw+Adj daily OHLCV via KIS OpenAPI")
	useFChart := fs.Bool("fchart", false, "collect delisted-inclusive adjusted daily OHLCV via Naver fchart")
	allowHoldout := fs.Bool("allow-holdout", false, "explicitly allow collecting dates after 20241231")
	checkCreds := fs.Bool("check-creds", false, "print safe non-secret credential presence diagnostics and exit")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	if *checkCreds {
		report := buildCredReport(secrets.Load())
		raw, err := json.MarshalIndent(report, "", "  ")
		if err != nil {
			logger.Error("marshal credential diagnostics failed", "err", err)
			return 1
		}
		fmt.Println(string(raw))
		return 0
	}

	endDate, err := timeline.ParseDate(*end)
	if err != nil {
		logger.Error("invalid --to date", "err", err)
		return 2
	}
	holdoutCutoff := timeline.MakeDate(2024, time.December, 31)
	if !*allowHoldout && endDate.After(holdoutCutoff) {
		logger.Error("refusing holdout collection without --allow-holdout", "to", *end)
		return 2
	}
	bgnDate, err := timeline.ParseDate(*bgn)
	if err != nil {
		logger.Error("invalid --from date", "err", err)
		return 2
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	if *detailTy != "" && *symbolsCSV == "" {
		key, err := opendart.LoadKey()
		if err != nil {
			logger.Error("load opendart key failed", "err", err)
			return 1
		}
		client := opendart.New(key, "")
		all, err := client.FetchListRange(ctx, bgnDate, endDate, *detailTy)
		if err != nil {
			logger.Error("opendart list fetch failed", "err", err)
			return 1
		}
		raw, _ := json.MarshalIndent(all, "", "  ")
		outPath := filepath.Join(*outDir, fmt.Sprintf("dart_%s_%s_%s.json", strings.ToLower(*detailTy), bgnDate.Compact(), endDate.Compact()))
		if err := forward.WriteFileAtomic(outPath, raw, 0o600); err != nil {
			logger.Error("write dart list failed", "err", err)
			return 1
		}
		logger.Info("opendart list collected", "detail_ty", *detailTy, "count", len(all), "path", outPath)
	}

	if *symbolsCSV != "" {
		syms := strings.Split(*symbolsCSV, ",")
		hadErr := false
		if *useKIS {
			cfg, err := kis.LoadConfigFromEnv(execution.ModePaper)
			if err != nil {
				logger.Error("load kis config failed", "err", err)
				return 1
			}
			kc, err := kis.NewClient(cfg)
			if err != nil {
				logger.Error("init kis client failed", "err", err)
				return 1
			}
			for _, sym := range syms {
				s := strings.TrimSpace(sym)
				if s == "" {
					continue
				}
				bars, err := kc.FetchDailyDualOHLCV(ctx, s, instrument.MarketKRXKOSPI, bgnDate, endDate)
				if err != nil {
					logger.Error("kis dual fetch failed", "symbol", s, "err", err)
					hadErr = true
					continue
				}
				raw, _ := json.Marshal(bars)
				p := filepath.Join(*outDir, "kis_dual", s+".json")
				if err := forward.WriteFileAtomic(p, raw, 0o600); err != nil {
					logger.Error("write kis dual failed", "symbol", s, "err", err)
					return 1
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
					hadErr = true
					continue
				}
				raw, _ := json.Marshal(bars)
				p := filepath.Join(*outDir, "fchart", s+".json")
				if err := forward.WriteFileAtomic(p, raw, 0o600); err != nil {
					logger.Error("write fchart failed", "symbol", s, "err", err)
					return 1
				}
				logger.Info("fchart bars saved", "symbol", s, "bars", len(bars))
			}
		}
		if hadErr {
			return 1
		}
	}
	return 0
}
