package mcpserver

import (
	"encoding/json"
	"fmt"
	"math"
	"strings"

	"github.com/darron/dbrain/internal/okf"
	"gopkg.in/yaml.v3"
)

const (
	defaultOKFGetChars = 8000
	maxOKFGetChars     = 50000
)

func (s *Server) toolOKFSearch(raw json.RawMessage) (map[string]interface{}, error) {
	var args struct {
		Query string `json:"query"`
		Limit int    `json:"limit"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, fmt.Errorf("decode okf search args: %w", err)
	}
	limit := defaultInt(args.Limit, 10)
	results, err := okf.SearchBundle(s.cfg.OKFDir, args.Query, limit)
	if err != nil {
		return nil, err
	}
	return toolOKResult(formatOKFSearchResults(s.cfg.OKFDir, args.Query, results), map[string]interface{}{
		"bundle":  s.cfg.OKFDir,
		"query":   strings.TrimSpace(args.Query),
		"count":   len(results),
		"results": results,
	}), nil
}

func (s *Server) toolOKFGet(raw json.RawMessage) (map[string]interface{}, error) {
	var args struct {
		Lookup          string `json:"lookup"`
		IncludeMarkdown bool   `json:"include_markdown"`
		MaxChars        int    `json:"max_chars"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, fmt.Errorf("decode okf get args: %w", err)
	}
	maxChars := boundedOKFMaxChars(args.MaxChars)
	concept, err := okf.GetBundleConcept(s.cfg.OKFDir, args.Lookup)
	if err != nil {
		return nil, err
	}
	for field, value := range concept.Frontmatter {
		concept.Frontmatter[field], err = okfJSONValue(value)
		if err != nil {
			return nil, fmt.Errorf("encode OKF frontmatter field %s: %w", field, err)
		}
	}
	body, bodyTruncated := truncateOKFMCPText(concept.Body, maxChars)
	markdown := ""
	markdownTruncated := false
	if args.IncludeMarkdown {
		markdown, markdownTruncated = truncateOKFMCPText(concept.Markdown, maxChars)
	}
	concept.Body = body
	concept.Markdown = markdown
	payload := map[string]interface{}{
		"bundle":             s.cfg.OKFDir,
		"include_markdown":   args.IncludeMarkdown,
		"max_chars":          maxChars,
		"body_truncated":     bodyTruncated,
		"markdown_truncated": markdownTruncated,
		"concept":            concept,
	}
	return toolOKResult(formatOKFConcept(concept, bodyTruncated, markdownTruncated), payload), nil
}

// YAML permits non-string mapping keys and non-finite floats. Represent just
// those values as YAML text, retaining JSON types elsewhere in the document.
func okfJSONValue(value any) (any, error) {
	switch v := value.(type) {
	case map[string]any:
		for k, element := range v {
			jsonValue, err := okfJSONValue(element)
			if err != nil {
				return nil, err
			}
			v[k] = jsonValue
		}
		return v, nil
	case []any:
		for i, element := range v {
			jsonValue, err := okfJSONValue(element)
			if err != nil {
				return nil, err
			}
			v[i] = jsonValue
		}
		return v, nil
	case float64:
		if !math.IsNaN(v) && !math.IsInf(v, 0) {
			return v, nil
		}
	case map[any]any:
		// A YAML mapping with non-string keys has no JSON object representation.
	default:
		return value, nil
	}
	encoded, err := yaml.Marshal(value)
	return strings.TrimSpace(string(encoded)), err
}

func boundedOKFMaxChars(value int) int {
	if value <= 0 {
		return defaultOKFGetChars
	}
	if value > maxOKFGetChars {
		return maxOKFGetChars
	}
	return value
}

func truncateOKFMCPText(value string, maxChars int) (string, bool) {
	value = strings.TrimSpace(value)
	if value == "" {
		return "", false
	}
	runes := []rune(value)
	if len(runes) <= maxChars {
		return value, false
	}
	return string(runes[:maxChars]) + "\n\n[Truncated by dbrain_okf_get max_chars.]", true
}

func formatOKFSearchResults(bundlePath, query string, results []okf.SearchResult) string {
	var b strings.Builder
	_, _ = fmt.Fprintf(&b, "OKF bundle: %s\n", bundlePath)
	if strings.TrimSpace(query) != "" {
		_, _ = fmt.Fprintf(&b, "Query: %s\n", strings.TrimSpace(query))
	}
	_, _ = fmt.Fprintf(&b, "Results: %d\n", len(results))
	for _, result := range results {
		_, _ = fmt.Fprintf(&b, "- [%s] %s (%s) id=%s", result.Type, result.Title, result.Path, result.ConceptID)
		if strings.TrimSpace(result.SourceKey) != "" {
			_, _ = fmt.Fprintf(&b, " source_key=%s", result.SourceKey)
		}
		b.WriteString("\n  ")
		b.WriteString(formatOKFSignals(result.ConceptSignals))
		b.WriteString("\n")
		if strings.TrimSpace(result.Snippet) != "" {
			_, _ = fmt.Fprintf(&b, "  %s\n", result.Snippet)
		}
	}
	return strings.TrimSpace(b.String())
}

func formatOKFConcept(concept okf.Concept, bodyTruncated, markdownTruncated bool) string {
	var b strings.Builder
	_, _ = fmt.Fprintf(&b, "OKF concept: [%s] %s\n", concept.Type, concept.Title)
	_, _ = fmt.Fprintf(&b, "Path: %s\n", concept.Path)
	_, _ = fmt.Fprintf(&b, "Concept ID: %s\n", concept.ConceptID)
	if strings.TrimSpace(concept.SourceKey) != "" {
		_, _ = fmt.Fprintf(&b, "Source key: %s\n", concept.SourceKey)
	}
	b.WriteString(formatOKFSignals(concept.ConceptSignals))
	b.WriteString("\n")
	if strings.TrimSpace(concept.Description) != "" {
		_, _ = fmt.Fprintf(&b, "\n%s\n", concept.Description)
	}
	if strings.TrimSpace(concept.Body) != "" {
		b.WriteString("\n")
		b.WriteString(concept.Body)
		if bodyTruncated {
			b.WriteString("\n")
		}
	}
	if markdownTruncated {
		b.WriteString("\nMarkdown was truncated in structured output.\n")
	}
	return strings.TrimSpace(b.String())
}

func formatOKFSignals(signals okf.ConceptSignals) string {
	text := fmt.Sprintf("Trust %s · Status %s · Freshness %s", signals.TrustTier, signals.Status, signals.Freshness)
	if signals.SupersededBy != "" {
		replacement := signals.ReplacementPath
		if replacement == "" {
			replacement = signals.SupersededBy
		}
		text += " · Superseded by " + replacement
	}
	return text
}
