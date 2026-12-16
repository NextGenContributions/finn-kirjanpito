package docs_test

import (
	"strings"
	"testing"
	"testing/fstest"

	embedded "github.com/nextgencontributions/finn-kirjanpito/docs"
	"github.com/nextgencontributions/finn-kirjanpito/internal/docs"
	"github.com/nextgencontributions/finn-kirjanpito/internal/web"
)

func TestEmbeddedIndexAndRead(t *testing.T) {
	help, err := web.HelpFS()
	if err != nil {
		t.Fatal(err)
	}
	idx, err := docs.NewIndex(embedded.FS, help)
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"docs/spec.md", "help/en/glossary.md", "help/fi/glossary.md", "docs/research/01-legal-framework.md"} {
		got, readErr := idx.Read(path, 1, 2)
		if readErr != nil || got.TotalLines < 2 || !strings.Contains(got.Content, "1: ") {
			t.Fatalf("read %s: %+v %v", path, got, readErr)
		}
		if _, readErr := idx.Read("docs/design/agent-experience-v2.md", 1, 2); readErr == nil {
			t.Fatal("design documents must not be included in the shipped index")
		}
	}
	for _, tc := range []struct {
		path       string
		start, end int
	}{{"docs/../spec.md", 1, 2}, {"docs/spec.md", -1, 2}, {"docs/spec.md", 1, 201}} {
		if _, readErr := idx.Read(tc.path, tc.start, tc.end); readErr == nil {
			t.Fatalf("accepted invalid range/path %+v", tc)
		}
	}
	if len(idx.Search("arvonlisävero", "fi", "help", 5)) == 0 {
		t.Fatal("Finnish search returned no results")
	}
}

func TestSearchRankingAndLanguage(t *testing.T) {
	repo := fstest.MapFS{
		"title.md": &fstest.MapFile{Data: []byte("# Äänestys\nother content")},
		"body.md":  &fstest.MapFile{Data: []byte("# Other\näänestys äänestys")},
	}
	help := fstest.MapFS{
		"fi/test.md": &fstest.MapFile{Data: []byte("# Äänestys\ntext")},
		"en/test.md": &fstest.MapFile{Data: []byte("# Äänestys\ntext")},
	}
	idx, err := docs.NewIndex(repo, help)
	if err != nil {
		t.Fatal(err)
	}
	results := idx.Search("Äänestys", "fi", "all", 10)
	if len(results) != 4 || results[0].Path != "help/fi/test.md" || results[len(results)-1].Path != "docs/body.md" {
		t.Fatalf("unexpected ranking: %+v", results)
	}
}
