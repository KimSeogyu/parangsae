package archcheck

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func runHeavyFuzz(t *testing.T, files map[string]string) (string, error) {
	t.Helper()
	root, err := FindRepoRoot()
	if err != nil {
		t.Fatal(err)
	}
	tmp := t.TempDir()
	writeTemp(t, tmp, "scripts/verify.sh", readRepoFile(t, root, "scripts", "verify.sh"))
	writeTemp(t, tmp, "go.mod", "module fuzzed\n\ngo 1.27\n")
	for rel, content := range files {
		writeTemp(t, tmp, rel, content)
	}
	cache, err := exec.Command("go", "env", "GOCACHE").Output()
	if err != nil {
		t.Fatal(err)
	}
	env := []string{"FUZZTIME=1x", "GOMAXPROCS=2", "GOCACHE=" + strings.TrimSpace(string(cache)), "TMPDIR=" + os.TempDir()}
	return isolatedCommand(t, tmp, env, "bash", filepath.Join("scripts", "verify.sh"), "heavy-fuzz")
}

func fuzzFile(pkg, target, body string) string {
	return "package " + pkg + "\nimport \"testing\"\nfunc " + target + "(f *testing.F) {\n\tf.Add(1)\n\tf.Fuzz(func(t *testing.T, n int) { " + body + " })\n}\n"
}

func TestHeavyFuzzRunsEveryFuzzFunctionOfTheModule(t *testing.T) {
	out, err := runHeavyFuzz(t, map[string]string{
		"a/a_test.go":       fuzzFile("a", "FuzzParserParse", "_ = n"),
		"b/b_test.go":       fuzzFile("b", "FuzzParserParse", "_ = n"),
		"b/other_test.go":   fuzzFile("b", "FuzzOther", "_ = n"),
		"plain/doc.go":      "package plain\n",
		"plain/doc_test.go": "package plain\nimport \"testing\"\nfunc TestPlain(t *testing.T) {}\n",
	})
	if err != nil {
		t.Fatalf("err=%v\n%s", err, out)
	}
	for _, want := range []string{"FuzzParserParse fuzzed/a ", "FuzzParserParse fuzzed/b ", "FuzzOther fuzzed/b "} {
		if !strings.Contains(out, "heavy-fuzz: "+want) {
			t.Errorf("target %q was not fuzzed\n%s", want, out)
		}
	}
	if got := strings.Count(out, "fuzz: elapsed:"); got < 3 {
		t.Errorf("want at least one fuzzing progress line per target, got %d\n%s", got, out)
	}
}

func TestHeavyFuzzFailsWhenItCannotFuzz(t *testing.T) {
	ghost := "package a\nimport (\n\t\"fmt\"\n\t\"os\"\n\t\"testing\"\n)\nfunc TestMain(m *testing.M) {\n\tfmt.Println(\"FuzzGhost\")\n\tos.Exit(m.Run())\n}\n"
	for name, c := range map[string]struct {
		src  string
		want string
	}{
		"no_target":       {"package a\nimport \"testing\"\nfunc TestPlain(t *testing.T) {}\n", "no fuzz targets found"},
		"listed_but_gone": {ghost, "FuzzGhost fuzzed/a fuzzed nothing"},
		"does_not_build":  {fuzzFile("a", "FuzzBroken", "undefined()"), "undefined: undefined"},
		"finds_a_crasher": {fuzzFile("a", "FuzzCrash", "t.Fatal(n)"), "--- FAIL: FuzzCrash"},
	} {
		if out, err := runHeavyFuzz(t, map[string]string{"a/a_test.go": c.src}); err == nil || !strings.Contains(out, c.want) {
			t.Errorf("%s: want a failure that says %q, err=%v\n%s", name, c.want, err, out)
		}
	}
}
