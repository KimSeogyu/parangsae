package forward

import (
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
)

func TestVerifyWritableAgreesWithWriteFileAtomicAndLeavesNothing(t *testing.T) {
	for name, tc := range map[string]struct {
		path     string
		writable bool
	}{
		"new file":                       {"new.json", true},
		"new directory":                  {filepath.Join("sub", "new.json"), true},
		"existing file":                  {"existing.json", true},
		"directory":                      {"taken", false},
		"new directory with a separator": {"sub" + string(filepath.Separator), false},
		"nested new directory":           {filepath.Join("a", "b") + string(filepath.Separator), false},
		"new directory with a dot":       {"sub" + string(filepath.Separator) + ".", false},
		"below a file":                   {filepath.Join("existing.json", "new.json"), false},
		"name above the length limit":    {strings.Repeat("n", 300), false},
		"new directory with such a name": {filepath.Join("sub", strings.Repeat("n", 300), "new.json"), false},
		"such a name in a new directory": {filepath.Join("sub", strings.Repeat("n", 300)), false},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			existing := filepath.Join(dir, "existing.json")
			if err := os.WriteFile(existing, []byte("kept"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(filepath.Join(dir, "taken"), 0o755); err != nil {
				t.Fatal(err)
			}
			path := dir + string(filepath.Separator) + tc.path
			if err := VerifyWritable(path); (err == nil) != tc.writable {
				t.Errorf("writable=%v, got %v", tc.writable, err)
			}
			var left []string
			if err := filepath.WalkDir(dir, func(p string, _ fs.DirEntry, err error) error {
				left = append(left, p)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			raw, err := os.ReadFile(existing)
			if err != nil || string(raw) != "kept" || len(left) != 3 {
				t.Errorf("the check must leave only the directory, the file and the subdirectory of the setup: %q left=%v err=%v", raw, left, err)
			}
			if err := WriteFileAtomic(path, []byte("x"), 0o600, 0o755); (err == nil) != tc.writable {
				t.Errorf("writing disagrees with the check: writable=%v, got %v", tc.writable, err)
			}
		})
	}
}

func TestVerifyWritableDoesNotDisturbRunsThatShareANewDirectory(t *testing.T) {
	const rounds, runs = 20, 8
	for range rounds {
		dir := filepath.Join(t.TempDir(), "out", "deep")
		var wg sync.WaitGroup
		for i := range runs {
			path := filepath.Join(dir, strconv.Itoa(i)+".json")
			wg.Go(func() {
				if err := VerifyWritable(path); err != nil {
					t.Errorf("a writable path was refused: %v", err)
				}
				if err := WriteFileAtomic(path, []byte("x"), 0o600, 0o755); err != nil {
					t.Errorf("another run's check broke this write: %v", err)
				}
			})
		}
		wg.Wait()
	}
}
