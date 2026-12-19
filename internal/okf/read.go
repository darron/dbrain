package okf

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/darron/dbrain/internal/vaultfs"
)

var searchWord = regexp.MustCompile(`[\pL\pN]+`)

func SearchBundle(root string, query string, limit int) ([]SearchResult, error) {
	root = strings.TrimSpace(root)
	if root == "" {
		return nil, fmt.Errorf("bundle path is required")
	}
	if limit <= 0 {
		limit = 10
	}
	query = strings.ToLower(strings.TrimSpace(query))
	word := searchWord.FindString(query)
	bundle, err := openManifestBundle(root)
	if err != nil {
		return nil, err
	}
	defer func() { _ = bundle.root.Close() }()
	now := time.Now()
	concepts := bundle.manifest.Concepts
	sort.Slice(concepts, func(i, j int) bool { return concepts[i].Path < concepts[j].Path })
	results := make([]SearchResult, 0, min(len(concepts), limit))
	for _, concept := range concepts {
		data, err := readConceptFile(bundle.root, concept.Path)
		if err != nil {
			continue
		}
		literalMatch := query == "" || strings.Contains(strings.ToLower(string(data)), query)
		if !literalMatch && !metadataMayMatch(data, concept.Path, query, word) {
			continue
		}
		parsed, err := parseConcept(data, concept, bundle.manifest.OKFVersion, now)
		if err != nil {
			continue
		}
		if !literalMatch && !strings.Contains(strings.ToLower(parsed.Title), query) && !strings.Contains(strings.ToLower(parsed.Description), query) {
			continue
		}
		bundle.resolveReplacement(&parsed)
		results = append(results, SearchResult{
			ConceptSignals: parsed.ConceptSignals,
			Path:           concept.Path,
			Type:           parsed.Type,
			Title:          parsed.Title,
			Description:    parsed.Description,
			ConceptID:      concept.ConceptID,
			SourceKey:      concept.SourceKey,
			SourceType:     concept.SourceType,
			Snippet:        snippetForQuery(string(data), query),
		})
		if len(results) >= limit {
			break
		}
	}
	return results, nil
}

// A folded or quoted YAML scalar can change punctuation and whitespace. A
// word within it still appears literally unless an escape or a tag (such as
// !!binary) encodes it. Avoid decoding unrelated headers in a large bundle.
func metadataMayMatch(data []byte, rel, query, word string) bool {
	if word == "" || strings.Contains(strings.ToLower(path.Base(rel)), query) {
		return true
	}
	header, _, err := splitFrontmatterBytes(data)
	if err != nil {
		return false
	}
	return bytes.ContainsAny(header, "\\!") || (word != query && strings.Contains(strings.ToLower(string(header)), word))
}

func GetBundleConcept(root string, lookup string) (Concept, error) {
	root = strings.TrimSpace(root)
	lookup = strings.TrimSpace(lookup)
	if root == "" {
		return Concept{}, fmt.Errorf("bundle path is required")
	}
	if lookup == "" {
		return Concept{}, fmt.Errorf("lookup is required")
	}
	bundle, err := openManifestBundle(root)
	if err != nil {
		return Concept{}, err
	}
	defer func() { _ = bundle.root.Close() }()
	var selected ManifestConcept
	for _, concept := range bundle.manifest.Concepts {
		if concept.Path == lookup || concept.ConceptID == lookup || concept.SourceKey == lookup {
			selected = concept
			break
		}
	}
	if selected.Path == "" {
		return Concept{}, fmt.Errorf("okf concept not found: %s", lookup)
	}
	data, err := readConceptFile(bundle.root, selected.Path)
	if err != nil {
		return Concept{}, fmt.Errorf("read okf concept %s: %w", selected.Path, err)
	}
	parsed, err := parseConcept(data, selected, bundle.manifest.OKFVersion, time.Now())
	if err != nil {
		return Concept{}, err
	}
	bundle.resolveReplacement(&parsed)
	return parsed, nil
}

type manifestBundle struct {
	root     *vaultfs.Root
	manifest Manifest
	listed   map[string]bool
}

func openManifestBundle(root string) (*manifestBundle, error) {
	confined, err := vaultfs.Open(root)
	if err != nil {
		return nil, err
	}
	var manifest Manifest
	data, err := readRegularBundleFile(confined, manifestFileName)
	if err == nil {
		err = json.Unmarshal(data, &manifest)
	}
	if err != nil {
		_ = confined.Close()
		return nil, fmt.Errorf("read okf manifest: %w", err)
	}
	return &manifestBundle{root: confined, manifest: manifest}, nil
}

func readRegularBundleFile(root *vaultfs.Root, rel string) ([]byte, error) {
	info, err := root.Inspect(rel)
	if err != nil {
		return nil, err
	}
	if !info.Regular {
		return nil, fmt.Errorf("%s is not a regular file", rel)
	}
	return root.ReadFile(rel)
}

func readConceptFile(root *vaultfs.Root, rel string) ([]byte, error) {
	if err := ValidateConceptPath(rel); err != nil {
		return nil, err
	}
	return readRegularBundleFile(root, rel)
}

func parseConcept(data []byte, selected ManifestConcept, version string, now time.Time) (Concept, error) {
	frontmatter, body, err := parseMarkdownDocument(data)
	if err != nil {
		return Concept{}, fmt.Errorf("parse okf concept %s: %w", selected.Path, err)
	}
	kind := okfString(frontmatter["type"])
	if kind == "" {
		return Concept{}, fmt.Errorf("%s is not an OKF concept", selected.Path)
	}
	return Concept{
		ConceptSignals: conceptSignals(frontmatter, version, now),
		Path:           selected.Path,
		Type:           kind,
		Title:          firstNonEmpty(okfString(frontmatter["title"]), strings.TrimSuffix(path.Base(selected.Path), ".md")),
		Description:    okfString(frontmatter["description"]),
		ConceptID:      selected.ConceptID,
		SourceKey:      selected.SourceKey,
		SourceType:     selected.SourceType,
		Frontmatter:    frontmatter,
		Markdown:       string(data),
		Body:           body,
	}, nil
}

func (bundle *manifestBundle) resolveReplacement(concept *Concept) {
	if concept.SupersededBy != "" {
		concept.ReplacementPath = bundle.replacementPath(concept.Path, concept.SupersededBy)
	}
}

func (bundle *manifestBundle) replacementPath(from, ref string) string {
	version := bundle.manifest.OKFVersion
	candidates, err := bundleTargetCandidates(from, ref, version == "" || version == "0.1" || version == "0.2")
	if err != nil || len(candidates) == 0 {
		return ""
	}
	if bundle.listed == nil {
		bundle.listed = make(map[string]bool, len(bundle.manifest.Concepts))
		for _, concept := range bundle.manifest.Concepts {
			bundle.listed[concept.Path] = true
		}
	}
	for _, rel := range candidates {
		metadata, err := bundle.root.Inspect(rel)
		if err != nil {
			var logicalErr *vaultfs.LogicalFileError
			if errors.As(err, &logicalErr) && logicalErr.Code == "missing" {
				continue
			}
			return ""
		}
		// A file-relative target that exists takes precedence over the
		// legacy fallback, even when it is an asset or an unlisted file.
		if !metadata.Regular || !bundle.listed[rel] || ValidateConceptPath(rel) != nil {
			return ""
		}
		data, err := bundle.root.ReadFile(rel)
		if err == nil {
			meta, _, err := parseMarkdownDocument(data)
			if err == nil && okfString(meta["type"]) != "" {
				return rel
			}
		}
		return ""
	}
	return ""
}

func snippetForQuery(text string, query string) string {
	text = cleanText(text)
	if text == "" {
		return ""
	}
	if query == "" {
		runes := []rune(text)
		if len(runes) > 240 {
			return string(runes[:240]) + "..."
		}
		return text
	}
	lower := strings.ToLower(text)
	idx := strings.Index(lower, query)
	if idx < 0 {
		return ""
	}
	match := utf8.RuneCountInString(lower[:idx])
	runes := []rune(text)
	start := max(0, match-100)
	end := min(len(runes), match+utf8.RuneCountInString(query)+140)
	snippet := strings.TrimSpace(string(runes[start:end]))
	if start > 0 {
		snippet = "..." + snippet
	}
	if end < len(runes) {
		snippet += "..."
	}
	return snippet
}
