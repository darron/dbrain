package okf

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/darron/dbrain/internal/vaultfs"
	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"
	"gopkg.in/yaml.v3"
)

func ValidateBundle(root string) (ValidationResult, error) {
	root = strings.TrimSpace(root)
	if root == "" {
		return ValidationResult{}, fmt.Errorf("bundle path is required")
	}
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return ValidationResult{}, fmt.Errorf("resolve bundle path: %w", err)
	}
	confined, err := vaultfs.Open(absRoot)
	if err != nil {
		return ValidationResult{}, fmt.Errorf("open bundle root: %w", err)
	}
	defer func() { _ = confined.Close() }()
	_, result, err := inspectBundleDetailed(context.Background(), confined, false)
	if err != nil {
		return ValidationResult{}, err
	}
	result.Bundle = absRoot
	return result, nil
}

func stripValidationSkippedRanges(text string) string {
	var out strings.Builder
	for {
		start := strings.Index(text, validationSkipBegin)
		if start < 0 {
			out.WriteString(text)
			return out.String()
		}
		out.WriteString(text[:start])
		afterStart := text[start+len(validationSkipBegin):]
		end := strings.Index(afterStart, validationSkipEnd)
		if end < 0 {
			return out.String()
		}
		text = afterStart[end+len(validationSkipEnd):]
	}
}

func hasFrontmatter(data []byte) bool {
	line, _, _ := bytes.Cut(bytes.TrimPrefix(data, []byte("\uFEFF")), []byte("\n"))
	return bytes.Equal(bytes.TrimSuffix(line, []byte("\r")), []byte("---"))
}

func splitMarkdownFrontmatter(data []byte) ([]byte, string, error) {
	header, body, err := splitFrontmatterBytes(data)
	return header, string(body), err
}

func splitFrontmatterBytes(data []byte) ([]byte, []byte, error) {
	if !hasFrontmatter(data) {
		return nil, nil, fmt.Errorf("missing YAML frontmatter")
	}
	_, header, _ := bytes.Cut(data, []byte("\n"))
	for rest := header; len(rest) > 0; {
		line, next, _ := bytes.Cut(rest, []byte("\n"))
		if bytes.Equal(bytes.TrimSuffix(line, []byte("\r")), []byte("---")) {
			return header[:len(header)-len(rest)], next, nil
		}
		rest = next
	}
	return nil, nil, fmt.Errorf("unterminated YAML frontmatter")
}

func parseMarkdownDocument(data []byte) (map[string]any, string, error) {
	header, body, err := splitMarkdownFrontmatter(data)
	if err != nil {
		return nil, "", err
	}
	mapping, err := decodeFrontmatterMapping(header)
	if err != nil {
		return nil, "", err
	}
	keepTimestampSpelling(mapping)
	var meta map[string]any
	if err := mapping.Decode(&meta); err != nil {
		return nil, "", fmt.Errorf("parse YAML frontmatter: %w", err)
	}
	return meta, body, nil
}

func decodeFrontmatterMapping(header []byte) (*yaml.Node, error) {
	var document yaml.Node
	decoder := yaml.NewDecoder(bytes.NewReader(header))
	if err := decoder.Decode(&document); err != nil {
		return nil, fmt.Errorf("parse YAML frontmatter: %w", err)
	}
	if len(document.Content) == 0 || document.Content[0].Kind != yaml.MappingNode {
		return nil, fmt.Errorf("YAML frontmatter must be a mapping")
	}
	if err := decoder.Decode(&yaml.Node{}); err != io.EOF {
		return nil, fmt.Errorf("YAML frontmatter must contain exactly one document")
	}
	return document.Content[0], nil
}

// yaml.v3 also recognizes local times without a zone. Keep the input value
// so all timestamp fields pass through the same RFC 3339 check.
func keepTimestampSpelling(node *yaml.Node) {
	if node.Tag == "!!timestamp" {
		node.Tag = "!!str"
	}
	for _, child := range node.Content {
		keepTimestampSpelling(child)
	}
}

var bundleMarkdown = goldmark.New(goldmark.WithExtensions(extension.Table, extension.Footnote))

func (links bundleLinks) checkBody(result *ValidationResult, rel, body string) {
	source := []byte(body)
	doc := bundleMarkdown.Parser().Parse(text.NewReader(source))
	var lastLogDate string
	_ = ast.Walk(doc, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if entering {
			switch node := n.(type) {
			case *ast.Link:
				links.check(result, rel, string(util.URLEscape(node.Destination, true)), false)
			case *ast.Heading:
				if node.Level == 2 && path.Base(rel) == "log.md" {
					date := string(node.Lines().Value(source))
					if _, err := time.Parse(time.DateOnly, date); err != nil {
						addValidationError(result, rel, "log headings must be dates in YYYY-MM-DD format")
					} else {
						if lastLogDate != "" && date > lastLogDate {
							addValidationError(result, rel, "log dates must be ordered newest first")
						}
						lastLogDate = date
					}
				}
			case *ast.Image:
				links.check(result, rel, string(util.URLEscape(node.Destination, true)), false)
			}
		}
		return ast.WalkContinue, nil
	})
}

type bundleLinks struct {
	existing map[string]bool
	omitted  map[string]bool
	legacy   bool
}

func (links bundleLinks) check(result *ValidationResult, from, dest string, pathField bool) {
	targets, err := bundleTargetCandidates(from, dest, links.legacy && pathField)
	if err != nil {
		result.Warnings = append(result.Warnings, from+": invalid URI reference "+dest)
		return
	}
	if len(targets) == 0 {
		return
	}
	for _, target := range targets {
		if links.existing[target] || links.omitted[from+"->"+target] {
			return
		}
	}
	result.BrokenInternalLinks++
	result.Warnings = append(result.Warnings, from+": unresolved link "+dest)
}

func addValidationError(result *ValidationResult, rel string, msg string) {
	result.Errors = append(result.Errors, rel+": "+msg)
}

// Source resources can describe a population in prose instead of identifying
// a file. An unescaped space is not part of an RFC 3986 URI reference.
func isScopeDescriptor(resource string) bool {
	return strings.ContainsAny(resource, " \t\r\n")
}

func (links bundleLinks) checkFrontmatter(result *ValidationResult, rel string, meta map[string]any) {
	warn := func(field, issue string) { result.Warnings = append(result.Warnings, rel+": "+field+" "+issue) }
	checkPath := func(field string, value any) {
		if okfAbsent(value) {
			return
		}
		dest := okfString(value)
		if dest == "" {
			warn(field, "must be a string")
			return
		}
		links.check(result, rel, dest, true)
	}
	checkTime := func(field string, value any) {
		if !okfAbsent(value) {
			if _, valid := okfTimestamp(value); !valid {
				warn(field, "has an invalid RFC 3339 date or date-time")
			}
		}
	}
	for _, field := range []string{"resource", "computation", "superseded_by"} {
		checkPath(field, meta[field])
	}
	for _, field := range []string{"executor", "attester"} {
		if okfAbsent(meta[field]) {
			continue
		}
		entry, ok := meta[field].(map[string]any)
		if !ok {
			warn(field, "must be a mapping")
			continue
		}
		checkPath(field+".resource", entry["resource"])
	}
	for _, value := range okfList(meta["sources"]) {
		source, _ := value.(map[string]any)
		resource := okfString(source["resource"])
		if resource == "" {
			warn("sources", "entry lacks a resource")
			continue
		}
		if !isScopeDescriptor(resource) {
			links.check(result, rel, resource, true)
		}
		checkTime("sources.last_modified", source["last_modified"])
	}
	for _, value := range okfList(meta["parameters"]) {
		entry, _ := value.(map[string]any)
		if okfString(entry["name"]) == "" || okfString(entry["type"]) == "" {
			warn("parameters", "entry requires name and type")
		}
	}
	for _, value := range okfList(meta["verified"]) {
		entry, _ := value.(map[string]any)
		_, validTime := okfTimestamp(entry["at"])
		if !validActor(okfString(entry["by"])) || !validTime {
			warn("verified", "entry requires an actor and valid timestamp")
		}
	}
	if !okfAbsent(meta["generated"]) {
		generated, _ := meta["generated"].(map[string]any)
		if !validActor(okfString(generated["by"])) {
			warn("generated", "requires an actor")
		}
		checkTime("generated.at", generated["at"])
	}
	checkTime("stale_after", meta["stale_after"])
	window, _ := meta["usage_window"].(map[string]any)
	checkTime("usage_window.from", window["from"])
	checkTime("usage_window.to", window["to"])
}
