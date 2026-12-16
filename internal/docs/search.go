// Package docs indexes embedded documentation and help articles.
package docs

import (
	"fmt"
	"io/fs"
	"path"
	"sort"
	"strings"
	"unicode"
)

type document struct {
	path, title, helpURL, body string
	lines                      []string
}

// Index is an immutable index of embedded markdown documents.
type Index struct {
	documents map[string]document
}

// Result describes a matching document.
type Result struct {
	Path       string  `json:"path"`
	Title      string  `json:"title"`
	HelpURL    string  `json:"help_url,omitempty"`
	Score      float64 `json:"score"`
	LineNumber int     `json:"line_number"`
	Snippet    string  `json:"snippet"`
}

// ReadResult contains numbered lines of an indexed document.
type ReadResult struct {
	Path       string `json:"path"`
	TotalLines int    `json:"total_lines"`
	StartLine  int    `json:"start_line"`
	EndLine    int    `json:"end_line"`
	HelpURL    string `json:"help_url,omitempty"`
	Content    string `json:"content"`
}

// NewIndex indexes markdown files in the docs and help filesystems.
func NewIndex(docFS, helpFS fs.FS) (*Index, error) {
	idx := &Index{documents: make(map[string]document)}
	for _, source := range []struct {
		fs     fs.FS
		prefix string
	}{{docFS, "docs"}, {helpFS, "help"}} {
		err := fs.WalkDir(source.fs, ".", func(name string, entry fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if entry.IsDir() || path.Ext(name) != ".md" {
				return nil
			}
			raw, err := fs.ReadFile(source.fs, name)
			if err != nil {
				return err
			}
			d := document{path: source.prefix + "/" + name, body: string(raw)}
			d.lines = strings.Split(d.body, "\n")
			d.title = strings.TrimSuffix(path.Base(name), ".md")
			for _, line := range d.lines {
				if strings.HasPrefix(line, "# ") {
					d.title = strings.TrimSpace(strings.TrimPrefix(line, "# "))
					break
				}
			}
			if source.prefix == "help" {
				d.helpURL = "/help/" + strings.TrimSuffix(path.Base(name), ".md")
			}
			idx.documents[d.path] = d
			return nil
		})
		if err != nil {
			return nil, fmt.Errorf("index %s: %w", source.prefix, err)
		}
	}
	return idx, nil
}

func words(s string) []string {
	return strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
}

// Search ranks matching documents, optionally restricting language, scope and count.
func (idx *Index) Search(query, lang, scope string, limit int) []Result {
	terms := words(query)
	if len(terms) == 0 {
		return []Result{}
	}
	if limit <= 0 {
		limit = 5
	}
	if limit > 15 {
		limit = 15
	}
	phrase := strings.ToLower(strings.TrimSpace(query))
	results := make([]Result, 0)
	for _, d := range idx.documents {
		if scope == "help" && !strings.HasPrefix(d.path, "help/") ||
			scope == "research" && !strings.HasPrefix(d.path, "docs/research/") ||
			scope == "docs" && !strings.HasPrefix(d.path, "docs/") {
			continue
		}
		body := strings.ToLower(d.body)
		title := strings.ToLower(d.title + " " + path.Base(d.path))
		score := 0.0
		if strings.Contains(body, phrase) {
			score += 10
		}
		if strings.Contains(title, phrase) {
			score += 15
		}
		headings := title
		for _, line := range d.lines {
			if strings.HasPrefix(line, "#") {
				headings += " " + strings.ToLower(line)
			}
		}
		for _, term := range terms {
			if strings.Contains(headings, term) {
				score += 5
			}
			score += float64(min(strings.Count(body, term), 6) * 2)
		}
		if score == 0 {
			continue
		}
		if strings.HasPrefix(d.path, "help/"+lang+"/") {
			score *= 1.25
		}
		bestLine, bestScore := 0, -1
		for n, line := range d.lines {
			lower := strings.ToLower(line)
			lineScore := 0
			if strings.Contains(lower, phrase) {
				lineScore += 10
			}
			for _, term := range terms {
				if strings.Contains(lower, term) {
					lineScore++
				}
			}
			if lineScore > bestScore {
				bestLine, bestScore = n, lineScore
			}
		}
		snippet := []rune(strings.Join(d.lines[max(0, bestLine-3):min(len(d.lines), bestLine+4)], "\n"))
		if len(snippet) > 500 {
			snippet = snippet[:500]
		}
		results = append(results, Result{d.path, d.title, d.helpURL, score, bestLine + 1, string(snippet)})
	}
	sort.Slice(results, func(i, j int) bool {
		if results[i].Score == results[j].Score {
			return results[i].Path < results[j].Path
		}
		return results[i].Score > results[j].Score
	})
	return results[:min(limit, len(results))]
}

// Read returns a bounded range from an indexed path; paths are not resolved on disk.
func (idx *Index) Read(name string, start, end int) (ReadResult, error) {
	d, ok := idx.documents[name]
	if !ok {
		return ReadResult{}, fmt.Errorf("document not found: %q", name)
	}
	if start == 0 {
		start = 1
	}
	if end == 0 {
		end = start + 119
	}
	if start < 1 || start > len(d.lines) || end < start || end-start >= 200 {
		return ReadResult{}, fmt.Errorf("invalid line range")
	}
	end = min(end, len(d.lines))
	var content strings.Builder
	for i := start; i <= end; i++ {
		fmt.Fprintf(&content, "%d: %s\n", i, d.lines[i-1])
	}
	return ReadResult{name, len(d.lines), start, end, d.helpURL, content.String()}, nil
}
