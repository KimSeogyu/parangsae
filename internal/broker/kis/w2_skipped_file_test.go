package kis

import (
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/secrets"
)

func w2CredentialEnv(set, accountNo string) map[string]string {
	return map[string]string{set + "_APP_KEY": "env-key", set + "_APP_SECRET": "env-secret", set + "_ACCOUNT_NO": accountNo}
}

func TestW2SkippedSecretsFileNeverSelectsAnotherAccount(t *testing.T) {
	liveFile := []string{"KIS_LIVE_APP_KEY=file-key", "KIS_LIVE_APP_SECRET=file-secret", "KIS_LIVE_ACCOUNT_NO=50000000-01"}
	paperFile := []string{"KIS_PAPER_APP_KEY=file-key", "KIS_PAPER_APP_SECRET=file-secret", "KIS_PAPER_ACCOUNT_NO=50000000-01"}
	cases := []struct {
		name        string
		mode        execution.Mode
		lines       []string
		perm        os.FileMode
		env         map[string]string
		wantAccount string
	}{
		{"readable_file_wins_over_generic_env", execution.ModeLive, liveFile, 0o600, w2CredentialEnv("KIS", "60000000-01"), "50000000/01"},
		{"wide_mode_file_with_generic_env", execution.ModeLive, liveFile, 0o644, w2CredentialEnv("KIS", "60000000-01"), ""},
		{"unreadable_file_with_generic_env", execution.ModeLive, liveFile, 0o000, w2CredentialEnv("KIS", "60000000-01"), ""},
		{"wide_mode_file_with_vts_env", execution.ModePaper, paperFile, 0o644, w2CredentialEnv("KIS_VTS", "60000000-01"), ""},
		{"unreadable_file_with_vts_env", execution.ModePaper, paperFile, 0o000, w2CredentialEnv("KIS_VTS", "60000000-01"), ""},
		{"complete_top_env_set_with_suffix", execution.ModeLive, liveFile, 0o644, w2CredentialEnv("KIS_LIVE", "60000000-22"), "60000000/22"},
		{"defaulted_product_code_with_wide_mode_file", execution.ModeLive, []string{"KIS_LIVE_PROD_CODE=22"}, 0o644, w2CredentialEnv("KIS_LIVE", "60000000"), ""},
		{"defaulted_product_code_with_unreadable_file", execution.ModeLive, []string{"KIS_LIVE_PROD_CODE=22"}, 0o000, w2CredentialEnv("KIS_LIVE", "60000000"), ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, path := wp8aStore(t, tc.lines, nil)
			if err := os.Chmod(path, tc.perm); err != nil {
				t.Fatal(err)
			}
			store := secrets.LoadFrom([]string{path}, func(k string) string { return tc.env[k] })
			cfg, err := LoadConfigFromStore(store, tc.mode)
			if tc.wantAccount != "" {
				if got := cfg.AccountNo + "/" + cfg.ProdCode; err != nil || got != tc.wantAccount {
					t.Fatalf("got %s err=%v want %s", got, err, tc.wantAccount)
				}
				return
			}
			if !errors.Is(err, ErrMissingCreds) || !errors.Is(err, secrets.ErrInsecurePermissions) {
				t.Fatalf("a skipped secrets file must fail closed, got account=%s/%s err=%v", cfg.AccountNo, cfg.ProdCode, err)
			}
			if !strings.Contains(err.Error(), path) {
				t.Fatalf("the error must name the skipped file: %v", err)
			}
			wp8aRequireNoValues(t, err, "env-key", "env-secret", "60000000")
		})
	}
}
