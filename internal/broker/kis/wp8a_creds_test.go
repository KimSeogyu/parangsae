package kis

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/secrets"
)

func wp8aStore(t *testing.T, fileLines []string, env map[string]string) (*secrets.Store, string) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "secrets.env")
	if err := os.WriteFile(p, []byte(strings.Join(fileLines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return secrets.LoadFrom([]string{p}, func(k string) string { return env[k] }), p
}

func wp8aRequireNoValues(t *testing.T, err error, values ...string) {
	t.Helper()
	for _, v := range values {
		if strings.Contains(err.Error(), v) {
			t.Fatalf("error leaked credential value %q: %v", v, err)
		}
	}
}

func TestWP8aGenericEnvNamesNeverMixIntoModeSpecificFileSet(t *testing.T) {
	store, path := wp8aStore(t, []string{
		"KIS_PAPER_APP_KEY=file-paper-key",
		"KIS_PAPER_APP_SECRET=file-paper-secret",
		"KIS_PAPER_ACCOUNT_NO=50000000-01",
	}, map[string]string{"KIS_APP_KEY": "env-generic-key", "KIS_ACCOUNT_NO": "60000000-01"})
	cfg, err := LoadConfigFromStore(store, execution.ModePaper)
	if err != nil {
		t.Fatalf("complete paper set in one file must load: %v", err)
	}
	if cfg.AppKey != "file-paper-key" || cfg.AppSecret != "file-paper-secret" || cfg.AccountNo != "50000000" || cfg.ProdCode != "01" {
		t.Fatalf("paper config mixed generic env names: key_is_file=%v secret_is_file=%v cano=%s prdt=%s", cfg.AppKey == "file-paper-key", cfg.AppSecret == "file-paper-secret", cfg.AccountNo, cfg.ProdCode)
	}
	status := CredentialStatus(store, execution.ModePaper)
	want := []string{"KIS_PAPER_APP_KEY", "KIS_PAPER_APP_SECRET", "KIS_PAPER_ACCOUNT_NO"}
	if len(status) != len(want) {
		t.Fatalf("unexpected status length: %+v", status)
	}
	for i, st := range status {
		if !st.Present || st.MatchedName != want[i] || st.Source != path {
			t.Fatalf("status[%d] must report the resolved set name and source, got %+v", i, st)
		}
	}
}

func TestWP8aModeSpecificKeyWithGenericAccountIsRejected(t *testing.T) {
	store, _ := wp8aStore(t, []string{
		"KIS_PAPER_APP_KEY=file-paper-key",
		"KIS_PAPER_APP_SECRET=file-paper-secret",
		"KIS_ACCOUNT_NO=22222222-01",
	}, nil)
	_, err := LoadConfigFromStore(store, execution.ModePaper)
	if !errors.Is(err, ErrMissingCreds) {
		t.Fatalf("paper key with generic account must fail closed with ErrMissingCreds, got %v", err)
	}
	if !strings.Contains(err.Error(), "KIS_PAPER_ACCOUNT_NO") {
		t.Fatalf("error must name the missing mode-specific account name: %v", err)
	}
	wp8aRequireNoValues(t, err, "file-paper-key", "file-paper-secret", "22222222")
}

func TestWP8aPartialEnvSetIsNotCompletedFromFile(t *testing.T) {
	store, _ := wp8aStore(t, []string{
		"KIS_PAPER_APP_KEY=file-paper-key",
		"KIS_PAPER_APP_SECRET=file-paper-secret",
		"KIS_PAPER_ACCOUNT_NO=50000000-01",
	}, map[string]string{"KIS_PAPER_APP_KEY": "env-paper-key"})
	_, err := LoadConfigFromStore(store, execution.ModePaper)
	if !errors.Is(err, ErrMissingCreds) {
		t.Fatalf("partial env paper set must not be completed from the file, got %v", err)
	}
	if !strings.Contains(err.Error(), "KIS_PAPER_APP_SECRET") || !strings.Contains(err.Error(), "KIS_PAPER_ACCOUNT_NO") {
		t.Fatalf("error must name the names missing from the env set: %v", err)
	}
	wp8aRequireNoValues(t, err, "file-paper-key", "env-paper-key", "file-paper-secret", "50000000")
}

func TestWP8aGenericEnvAccountDoesNotOverrideModeSpecificFileAccount(t *testing.T) {
	store, _ := wp8aStore(t, []string{
		"KIS_PAPER_APP_KEY=paperkey",
		"KIS_PAPER_APP_SECRET=papersecret",
		"KIS_PAPER_ACCOUNT_NO=50000000-01",
	}, map[string]string{"KIS_ACCOUNT_NO": "60000000-01"})
	cfg, err := LoadConfigFromStore(store, execution.ModePaper)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.AccountNo != "50000000" {
		t.Fatalf("paper app key from file paired with generic env account %s", cfg.AccountNo)
	}
}

func TestWP8aGenericProdCodeConflictWithModeSpecificAccountFailsClosed(t *testing.T) {
	cases := []struct {
		name  string
		mode  execution.Mode
		lines []string
	}{
		{"paper_embedded_suffix", execution.ModePaper, []string{"KIS_PAPER_APP_KEY=k1", "KIS_PAPER_APP_SECRET=s1", "KIS_PAPER_ACCOUNT_NO=1234567802", "KIS_PROD_CODE=01"}},
		{"paper_default_suffix", execution.ModePaper, []string{"KIS_PAPER_APP_KEY=k1", "KIS_PAPER_APP_SECRET=s1", "KIS_PAPER_ACCOUNT_NO=12345678", "KIS_PROD_CODE=22"}},
		{"live_pension_account", execution.ModeLive, []string{"KIS_LIVE_APP_KEY=k1", "KIS_LIVE_APP_SECRET=s1", "KIS_LIVE_ACCOUNT_NO=87654321-22", "KIS_ACNT_PRDT_CD=01"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store, _ := wp8aStore(t, tc.lines, nil)
			cfg, err := LoadConfigFromStore(store, tc.mode)
			if !errors.Is(err, ErrMissingCreds) {
				t.Fatalf("generic product code conflicting with a mode-specific account must fail closed, got cfg prdt=%s err=%v", cfg.ProdCode, err)
			}
			if !strings.Contains(err.Error(), "KIS_PROD_CODE") && !strings.Contains(err.Error(), "KIS_ACNT_PRDT_CD") {
				t.Fatalf("error must name the generic product code name: %v", err)
			}
		})
	}
}

func TestWP8aProductCodeResolutionWithinOneSet(t *testing.T) {
	cases := []struct {
		name     string
		mode     execution.Mode
		lines    []string
		wantCano string
		wantPrdt string
	}{
		{"generic_agrees_with_suffix", execution.ModePaper, []string{"KIS_PAPER_APP_KEY=k1", "KIS_PAPER_APP_SECRET=s1", "KIS_PAPER_ACCOUNT_NO=1234567802", "KIS_PROD_CODE=02"}, "12345678", "02"},
		{"mode_specific_prod_code_wins", execution.ModePaper, []string{"KIS_PAPER_APP_KEY=k1", "KIS_PAPER_APP_SECRET=s1", "KIS_PAPER_ACCOUNT_NO=1234567802", "KIS_PAPER_PROD_CODE=22", "KIS_PROD_CODE=01"}, "12345678", "22"},
		{"generic_set_uses_generic_prod_code", execution.ModeLive, []string{"KIS_APP_KEY=k1", "KIS_APP_SECRET=s1", "KIS_ACCOUNT_NO=87654321", "KIS_PROD_CODE=22"}, "87654321", "22"},
		{"live_suffix_without_generic", execution.ModeLive, []string{"KIS_LIVE_APP_KEY=k1", "KIS_LIVE_APP_SECRET=s1", "KIS_LIVE_ACCOUNT_NO=87654321-22"}, "87654321", "22"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store, _ := wp8aStore(t, tc.lines, nil)
			cfg, err := LoadConfigFromStore(store, tc.mode)
			if err != nil {
				t.Fatalf("load failed: %v", err)
			}
			if cfg.AccountNo != tc.wantCano || cfg.ProdCode != tc.wantPrdt {
				t.Fatalf("got %s/%s want %s/%s", cfg.AccountNo, cfg.ProdCode, tc.wantCano, tc.wantPrdt)
			}
		})
	}
}

func TestWP8aAccountNumberShapeValidatedAtLoad(t *testing.T) {
	bad := []string{"12345678 01", "1234-5678-01", "123456789", "12345678901", "１２３４５６７８０１", "1234567-801", "12345678-1", "12345678-001", "ABCDEFGH-01", "1234567", "12345678-"}
	for _, acct := range bad {
		store, _ := wp8aStore(t, []string{"KIS_PAPER_APP_KEY=k1", "KIS_PAPER_APP_SECRET=s1", "KIS_PAPER_ACCOUNT_NO=" + acct}, nil)
		cfg, err := LoadConfigFromStore(store, execution.ModePaper)
		if !errors.Is(err, ErrMissingCreds) {
			t.Errorf("account %q accepted as CANO=%q ACNT_PRDT_CD=%q err=%v", acct, cfg.AccountNo, cfg.ProdCode, err)
			continue
		}
		if !strings.Contains(err.Error(), "KIS_PAPER_ACCOUNT_NO") {
			t.Errorf("account shape error must name the variable: %v", err)
		}
		wp8aRequireNoValues(t, err, acct)
	}
	for _, prod := range []string{"1", "001", "AB", "０１"} {
		store, _ := wp8aStore(t, []string{"KIS_PAPER_APP_KEY=k1", "KIS_PAPER_APP_SECRET=s1", "KIS_PAPER_ACCOUNT_NO=12345678", "KIS_PAPER_PROD_CODE=" + prod}, nil)
		cfg, err := LoadConfigFromStore(store, execution.ModePaper)
		if !errors.Is(err, ErrMissingCreds) {
			t.Errorf("product code %q accepted as %q err=%v", prod, cfg.ProdCode, err)
			continue
		}
		if !strings.Contains(err.Error(), "KIS_PAPER_PROD_CODE") {
			t.Errorf("product code shape error must name the variable: %v", err)
		}
	}
	good := map[string][2]string{
		"12345678":    {"12345678", "01"},
		"1234567802":  {"12345678", "02"},
		"12345678-03": {"12345678", "03"},
	}
	for acct, want := range good {
		store, _ := wp8aStore(t, []string{"KIS_PAPER_APP_KEY=k1", "KIS_PAPER_APP_SECRET=s1", "KIS_PAPER_ACCOUNT_NO=" + acct}, nil)
		cfg, err := LoadConfigFromStore(store, execution.ModePaper)
		if err != nil || cfg.AccountNo != want[0] || cfg.ProdCode != want[1] {
			t.Errorf("account %q: got %s/%s err=%v want %s/%s", acct, cfg.AccountNo, cfg.ProdCode, err, want[0], want[1])
		}
	}
}

func TestWP8aGenericSetProdCodeMustAgreeWithEmbeddedSuffix(t *testing.T) {
	cases := []struct {
		name    string
		lines   []string
		wantErr string
		want    string
	}{
		{"generic_prod_code_differs", []string{"KIS_APP_KEY=k1", "KIS_APP_SECRET=s1", "KIS_ACCOUNT_NO=1234567822", "KIS_PROD_CODE=01"}, "KIS_PROD_CODE", ""},
		{"generic_alias_differs", []string{"KIS_APP_KEY=k1", "KIS_APP_SECRET=s1", "KIS_ACCOUNT_NO=12345678-22", "KIS_ACNT_PRDT_CD=01"}, "KIS_ACNT_PRDT_CD", ""},
		{"generic_aliases_disagree", []string{"KIS_APP_KEY=k1", "KIS_APP_SECRET=s1", "KIS_ACCOUNT_NO=12345678", "KIS_PROD_CODE=22", "KIS_ACNT_PRDT_CD=01"}, "KIS_ACNT_PRDT_CD", ""},
		{"generic_prod_code_agrees", []string{"KIS_APP_KEY=k1", "KIS_APP_SECRET=s1", "KIS_ACCOUNT_NO=1234567822", "KIS_PROD_CODE=22"}, "", "22"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store, path := wp8aStore(t, tc.lines, nil)
			cfg, err := LoadConfigFromStore(store, execution.ModeLive)
			if tc.wantErr == "" {
				if err != nil || cfg.AccountNo != "12345678" || cfg.ProdCode != tc.want {
					t.Fatalf("got %s/%s err=%v want 12345678/%s", cfg.AccountNo, cfg.ProdCode, err, tc.want)
				}
				return
			}
			if !errors.Is(err, ErrMissingCreds) || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("a generic product code disagreeing with the account must fail closed naming %s, got prdt=%s err=%v", tc.wantErr, cfg.ProdCode, err)
			}
			wp8aRequireNoValues(t, err, "12345678", path)
		})
	}
}

func TestWP8aSelectedSetProdCodeInAnotherSourceMustAgree(t *testing.T) {
	cases := []struct {
		name    string
		mode    execution.Mode
		env     map[string]string
		lines   []string
		wantErr string
		want    string
	}{
		{"live_env_set_file_prod_code", execution.ModeLive, map[string]string{"KIS_LIVE_APP_KEY": "k", "KIS_LIVE_APP_SECRET": "s", "KIS_LIVE_ACCOUNT_NO": "12345678"}, []string{"KIS_LIVE_PROD_CODE=22"}, "KIS_LIVE_PROD_CODE", ""},
		{"paper_env_set_file_prod_code", execution.ModePaper, map[string]string{"KIS_PAPER_APP_KEY": "k", "KIS_PAPER_APP_SECRET": "s", "KIS_PAPER_ACCOUNT_NO": "12345678"}, []string{"KIS_PAPER_PROD_CODE=22"}, "KIS_PAPER_PROD_CODE", ""},
		{"generic_env_set_file_prod_code", execution.ModeLive, map[string]string{"KIS_APP_KEY": "k", "KIS_APP_SECRET": "s", "KIS_ACCOUNT_NO": "12345678-22"}, []string{"KIS_PROD_CODE=01"}, "KIS_PROD_CODE", ""},
		{"file_prod_code_agrees_with_suffix", execution.ModeLive, map[string]string{"KIS_LIVE_APP_KEY": "k", "KIS_LIVE_APP_SECRET": "s", "KIS_LIVE_ACCOUNT_NO": "12345678-22"}, []string{"KIS_LIVE_PROD_CODE=22"}, "", "22"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store, path := wp8aStore(t, tc.lines, tc.env)
			cfg, err := LoadConfigFromStore(store, tc.mode)
			if tc.wantErr == "" {
				if err != nil || cfg.ProdCode != tc.want {
					t.Fatalf("got prdt=%s err=%v want %s", cfg.ProdCode, err, tc.want)
				}
				return
			}
			if !errors.Is(err, ErrMissingCreds) || !strings.Contains(err.Error(), tc.wantErr) || !strings.Contains(err.Error(), "from file") {
				t.Fatalf("a product code for the selected set in another source must fail closed naming %s and its source, got prdt=%s err=%v", tc.wantErr, cfg.ProdCode, err)
			}
			wp8aRequireNoValues(t, err, path, filepath.Dir(path))
		})
	}
}

func TestWP8aBaseURLComesOnlyFromTheSelectedSetFamily(t *testing.T) {
	const custom = "https://kis.example.test:9443"
	cases := []struct {
		name  string
		mode  execution.Mode
		lines []string
		env   map[string]string
		want  string
	}{
		{"paper_set_ignores_generic_base_url", execution.ModePaper, []string{"KIS_PAPER_APP_KEY=k", "KIS_PAPER_APP_SECRET=s", "KIS_PAPER_ACCOUNT_NO=12345678"}, map[string]string{"KIS_BASE_URL": BaseURLLive}, BaseURLPaper},
		{"live_set_ignores_generic_base_url", execution.ModeLive, []string{"KIS_LIVE_APP_KEY=k", "KIS_LIVE_APP_SECRET=s", "KIS_LIVE_ACCOUNT_NO=12345678"}, map[string]string{"KIS_BASE_URL": custom}, BaseURLLive},
		{"vts_set_ignores_paper_base_url", execution.ModePaper, []string{"KIS_VTS_APP_KEY=k", "KIS_VTS_APP_SECRET=s", "KIS_VTS_ACCOUNT_NO=12345678", "KIS_PAPER_BASE_URL=" + custom}, nil, BaseURLPaper},
		{"paper_set_uses_paper_base_url", execution.ModePaper, []string{"KIS_PAPER_APP_KEY=k", "KIS_PAPER_APP_SECRET=s", "KIS_PAPER_ACCOUNT_NO=12345678"}, map[string]string{"KIS_PAPER_BASE_URL": custom}, custom},
		{"vts_set_uses_vts_base_url", execution.ModePaper, []string{"KIS_VTS_APP_KEY=k", "KIS_VTS_APP_SECRET=s", "KIS_VTS_ACCOUNT_NO=12345678", "KIS_VTS_BASE_URL=" + custom}, nil, custom},
		{"generic_set_uses_generic_base_url", execution.ModePaper, []string{"KIS_APP_KEY=k", "KIS_APP_SECRET=s", "KIS_ACCOUNT_NO=12345678"}, map[string]string{"KIS_BASE_URL": custom}, custom},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store, _ := wp8aStore(t, tc.lines, tc.env)
			cfg, err := LoadConfigFromStore(store, tc.mode)
			if err != nil {
				t.Fatal(err)
			}
			if cfg.BaseURL != tc.want {
				t.Fatalf("base URL %q want %q", cfg.BaseURL, tc.want)
			}
		})
	}
}
