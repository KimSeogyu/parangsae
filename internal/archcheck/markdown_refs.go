package archcheck

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

var (
	markdownInlineCode   = regexp.MustCompile("`[^`]*`")
	markdownLink         = regexp.MustCompile(`\]\(<?([^)>\s]+)>?(?:\s+"[^"]*")?\)`)
	markdownLinkScheme   = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9+.-]*:`)
	markdownSourceAnchor = regexp.MustCompile("`\\[([\\w./-]+\\.(?:go|sh|py|json|yml|md|tla))(?::([^\\]`]+))?\\]`")
)

type markdownChecker struct {
	repoRoot   string
	symbols    map[string]map[string]bool
	headings   map[string]map[string]bool
	violations []Violation
}

func CheckMarkdownRefs(repoRoot string) ([]Violation, error) {
	c := &markdownChecker{
		repoRoot: repoRoot,
		symbols:  make(map[string]map[string]bool),
		headings: make(map[string]map[string]bool),
	}
	if err := filepath.WalkDir(repoRoot, c.walk); err != nil {
		return nil, err
	}
	return c.violations, nil
}

func (c *markdownChecker) walk(path string, entry fs.DirEntry, err error) error {
	if err != nil {
		return err
	}
	if entry.IsDir() {
		if path != c.repoRoot && c.skipsDir(path, entry.Name()) {
			return filepath.SkipDir
		}
		return nil
	}
	if filepath.Ext(path) != ".md" {
		return nil
	}
	return c.checkFile(path)
}

func (c *markdownChecker) skipsDir(path, name string) bool {
	if path == filepath.Join(c.repoRoot, ".github") {
		return false
	}
	frozen := path == filepath.Join(c.repoRoot, "research", "prereg")
	output := &pkgDiscoverer{repoRoot: c.repoRoot}
	return frozen || shouldSkipDir(name) || output.isRootOutputDir(path)
}

func (c *markdownChecker) checkFile(path string) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	for i, line := range markdownProseLines(string(raw)) {
		for _, m := range markdownSourceAnchor.FindAllStringSubmatch(line, -1) {
			if err := c.checkAnchor(path, i+1, m); err != nil {
				return err
			}
		}
		for _, m := range markdownLink.FindAllStringSubmatch(markdownInlineCode.ReplaceAllString(line, ""), -1) {
			if err := c.checkLink(path, i+1, m[1]); err != nil {
				return err
			}
		}
	}
	return nil
}

func markdownProseLines(text string) []string {
	lines := strings.Split(text, "\n")
	fence := ""
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		switch {
		case fence != "":
			if strings.HasPrefix(trimmed, fence) {
				fence = ""
			}
			lines[i] = ""
		case strings.HasPrefix(trimmed, "```"), strings.HasPrefix(trimmed, "~~~"):
			fence = trimmed[:3]
			lines[i] = ""
		}
	}
	return lines
}

func (c *markdownChecker) checkAnchor(doc string, line int, m []string) error {
	target, found := c.resolveSource(doc, m[1])
	if !found {
		c.report(doc, line, fmt.Sprintf("%s names a file that does not exist", m[0]))
		return nil
	}
	if m[2] == "" {
		return nil
	}
	declared, err := c.declares(target, m[2])
	if err != nil {
		return err
	}
	if !declared {
		c.report(doc, line, fmt.Sprintf("%s: %s does not declare %s", m[0], m[1], m[2]))
	}
	return nil
}

func (c *markdownChecker) resolveSource(doc, ref string) (string, bool) {
	for _, base := range []string{filepath.Dir(doc), c.repoRoot} {
		candidate := filepath.Join(base, filepath.FromSlash(ref))
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
			return candidate, true
		}
	}
	return "", false
}

func (c *markdownChecker) checkLink(doc string, line int, target string) error {
	if markdownLinkScheme.MatchString(target) {
		return nil
	}
	ref, fragment, _ := strings.Cut(target, "#")
	path := doc
	if ref != "" {
		path = filepath.Join(filepath.Dir(doc), filepath.FromSlash(ref))
	}
	if _, err := os.Stat(path); err != nil {
		c.report(doc, line, fmt.Sprintf("link target %s does not exist", target))
		return nil
	}
	if fragment == "" || filepath.Ext(path) != ".md" {
		return nil
	}
	headings, err := c.headingsOf(path)
	if err != nil {
		return err
	}
	if !headings[fragment] {
		c.report(doc, line, fmt.Sprintf("link target %s names a heading that does not exist", target))
	}
	return nil
}

func (c *markdownChecker) report(doc string, line int, msg string) {
	rel, err := filepath.Rel(c.repoRoot, doc)
	if err != nil {
		rel = doc
	}
	c.violations = append(c.violations, Violation{File: filepath.ToSlash(rel), Line: line, Rule: "markdown_ref", Msg: msg})
}
