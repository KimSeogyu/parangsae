package main

import (
	"os"
	"regexp"
	"testing"
)

func TestReadmeCourtFlagAnchorsNameTheFileThatDefinesTheFlag(t *testing.T) {
	t.Parallel()
	readme, err := os.ReadFile("README.md")
	if err != nil {
		t.Fatal(err)
	}
	anchors := regexp.MustCompile("`\\[(court\\w*\\.go):--([a-z0-9-]+)\\]`").FindAllStringSubmatch(string(readme), -1)
	if len(anchors) == 0 {
		t.Fatal("README.md has no court flag anchors")
	}
	for _, anchor := range anchors {
		source, err := os.ReadFile(anchor[1])
		if err != nil {
			t.Errorf("%s: %v", anchor[0], err)
			continue
		}
		if !regexp.MustCompile(`Var\(&\w+\.\w+, "` + anchor[2] + `", `).Match(source) {
			t.Errorf("%s: %s does not define --%s", anchor[0], anchor[1], anchor[2])
		}
	}
}
