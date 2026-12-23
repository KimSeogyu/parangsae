package archcheck

import (
	"slices"
	"testing"
)

const markdownFixtureSource = `package pkg

import "flag"

const Limit = 1

var ErrFull = error(nil)

type Book struct{ depth int }

type Port interface{ Submit() }

type Box[T any] struct{ value T }

func (*Book) Push() {}

func (Book) Len() int { return 0 }

func (*Box[T]) Open() {}

func Run(fs *flag.FlagSet, dry *bool) { fs.BoolVar(dry, "dry-run", false, "") }
`

func markdownFindings(t *testing.T, doc string) []string {
	t.Helper()
	root := t.TempDir()
	writeTemp(t, root, "pkg/book.go", markdownFixtureSource)
	writeTemp(t, root, "scripts/run.sh", "cmd_go() {\n  true\n}\n")
	writeTemp(t, root, "docs/guide.md", "# Guide\n\n## Fill size of `KRX` ETFs\n\n## Notes\n\n## Notes\n")
	writeTemp(t, root, "pkg/README.md", doc)
	violations, err := CheckMarkdownRefs(root)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, v := range violations {
		got = append(got, v.String())
	}
	return got
}

func TestRepoMarkdownLinksAndSourceAnchorsResolve(t *testing.T) {
	root, err := FindRepoRoot()
	if err != nil {
		t.Fatal(err)
	}
	violations, err := CheckMarkdownRefs(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range violations {
		t.Error(v)
	}
}

func TestMarkdownRefsThatResolveAreAccepted(t *testing.T) {
	for _, doc := range []string{
		"`[book.go]` `[pkg/book.go:Limit]` `[../pkg/book.go:ErrFull]`",
		"`[book.go:Book]` `[book.go:Book.depth]` `[book.go:Port.Submit]` `[book.go:Box.Open]`",
		"`[book.go:(*Book).Push]` `[book.go:Book.Push]` `[book.go:Book.Len]` `[book.go:Run]`",
		"`[book.go:--dry-run]` `[scripts/run.sh:cmd_go]`",
		"[guide](../docs/guide.md) [dir](../docs) [web](https://example.com/none.md) [mail](mailto:a@example.com)",
		"[size](../docs/guide.md#fill-size-of-krx-etfs) [second](../docs/guide.md#notes-1)",
		"# Here\n\n[self](#here)",
		"```text\n`[gone.go:Run]` [x](gone.md)\n```",
		"the interval `[0, 1]` and the code `[x](gone.md)`",
	} {
		if got := markdownFindings(t, doc); len(got) != 0 {
			t.Errorf("%q: unexpected findings %v", doc, got)
		}
	}
}

func TestPlantedBrokenMarkdownRefsAreReported(t *testing.T) {
	for doc, want := range map[string]string{
		"`[gone.go:Run]`":                      "pkg/README.md:1 [markdown_ref] `[gone.go:Run]` names a file that does not exist",
		"\n`[book.go:Gone]`":                   "pkg/README.md:2 [markdown_ref] `[book.go:Gone]`: book.go does not declare Gone",
		"`[book.go:(*Book).Len]`":              "pkg/README.md:1 [markdown_ref] `[book.go:(*Book).Len]`: book.go does not declare (*Book).Len",
		"`[book.go:--ErrFull]`":                "pkg/README.md:1 [markdown_ref] `[book.go:--ErrFull]`: book.go does not declare --ErrFull",
		"`[book.go:--gone]`":                   "pkg/README.md:1 [markdown_ref] `[book.go:--gone]`: book.go does not declare --gone",
		"`[scripts/run.sh:cmd]`":               "pkg/README.md:1 [markdown_ref] `[scripts/run.sh:cmd]`: scripts/run.sh does not declare cmd",
		"[guide](../docs/gone.md)":             "pkg/README.md:1 [markdown_ref] link target ../docs/gone.md does not exist",
		"[`code`](gone.go)":                    "pkg/README.md:1 [markdown_ref] link target gone.go does not exist",
		"[part](../docs/guide.md#gone)":        "pkg/README.md:1 [markdown_ref] link target ../docs/guide.md#gone names a heading that does not exist",
		"```\n```\n[after the fence](gone.md)": "pkg/README.md:3 [markdown_ref] link target gone.md does not exist",
	} {
		if got := markdownFindings(t, doc); !slices.Equal(got, []string{want}) {
			t.Errorf("%q: got %v, want %q", doc, got, want)
		}
	}
}

func TestMarkdownRefsInFrozenAndGeneratedDirectoriesAreIgnored(t *testing.T) {
	root := t.TempDir()
	broken := "[gone](gone.md)\n"
	for _, rel := range []string{"research/prereg/a.md", "data/run/b.md", "vendor/c.md", ".cache/d.md", "x/testdata/e.md"} {
		writeTemp(t, root, rel, broken)
	}
	for _, rel := range []string{".github/template.md", "research/report.md"} {
		writeTemp(t, root, rel, broken)
	}
	violations, err := CheckMarkdownRefs(root)
	if err != nil {
		t.Fatal(err)
	}
	var files []string
	for _, v := range violations {
		files = append(files, v.File)
	}
	if want := []string{".github/template.md", "research/report.md"}; !slices.Equal(files, want) {
		t.Fatalf("files with findings = %v, want %v", files, want)
	}
}
