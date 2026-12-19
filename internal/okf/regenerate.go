package okf

import (
	"errors"
	"fmt"
	"maps"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// Read only regular documents under the old bundle. A preservation failure
// leaves that bundle in place, since all writes still go to staging.
func previousDocument(root *os.Root, path string) ([]byte, error) {
	if root == nil {
		return nil, nil
	}
	info, err := root.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("inspect previous %s: %w", path, err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("previous %s is not a regular document", path)
	}
	data, err := root.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read previous %s: %w", path, err)
	}
	return data, nil
}

func mergePreviousFrontmatter(doc Document, current *yaml.Node, body string, previous []byte) error {
	header, oldBody, err := splitMarkdownFrontmatter(previous)
	if err != nil {
		return err
	}
	old, err := decodeFrontmatterMapping(header)
	if err != nil {
		return err
	}
	// Decoding also checks duplicate keys that parsing into yaml.Node permits.
	var checked map[string]any
	if err := old.Decode(&checked); err != nil {
		return err
	}
	if doc.Path == "index.md" {
		for i := 0; i < len(old.Content); i += 2 {
			key := old.Content[i]
			if key.Value == "okf_version" {
				continue
			}
			if slot := mappingSlot(current, key.Value); slot != nil {
				*slot = old.Content[i+1]
			} else {
				current.Content = append(current.Content, key, old.Content[i+1])
			}
		}
		return nil
	}

	if id := mappingValue(current, "dbrain_concept_id"); id != nil {
		if priorID, exists := checked["dbrain_concept_id"]; exists && priorID != id.Value {
			return fmt.Errorf("existing document identifies a different dbrain concept than %q", id.Value)
		}
	}
	owned := func(key string) bool {
		switch key {
		case "type", "title", "description", "resource", "tags", "generated", "sources":
			return true
		}
		return slices.ContainsFunc(doc.Fields, func(f Field) bool { return f.Name == key })
	}
	keepUnownedFields(current, old, owned)
	generated, oldGenerated := mappingValue(current, "generated"), mappingValue(old, "generated")
	keepUnownedFields(generated, oldGenerated, func(key string) bool { return key == "by" || key == "at" })
	mergeSourceExtensions(doc.Path, mappingValue(current, "sources"), mappingValue(old, "sources"))

	// The export time describes the first rendering or a substantive rewrite.
	// A refresh of the same content keeps the previous review boundary. Compare
	// metadata after merging other producers' fields so reviews and annotations
	// themselves never invalidate a review.
	if sameGeneratedBody(doc.Path, body, oldBody) {
		var rendered map[string]any
		if err := current.Decode(&rendered); err != nil {
			return err
		}
		normalizeComparableMetadata(doc.Path, rendered, owned)
		normalizeComparableMetadata(doc.Path, checked, owned)
		at := mappingValue(oldGenerated, "at")
		if at != nil && reflect.DeepEqual(rendered, checked) {
			if _, valid := okfTimestamp(at.Value); valid {
				if slot := mappingSlot(generated, "at"); slot != nil {
					*slot = at
				}
			}
		}
	}
	return nil
}

func normalizeComparableMetadata(from string, meta map[string]any, owned func(string) bool) {
	// Only fields that the export rewrites can represent a content change.
	// Preserved annotations can even contain values unequal to themselves (NaN).
	maps.DeleteFunc(meta, func(key string, _ any) bool { return !owned(key) || key == "generated" })
	normalizeResource := func(fields map[string]any) {
		if resource, ok := fields["resource"].(string); ok {
			fields["resource"] = string(canonicalLink(from, []byte(resource)))
		}
	}
	normalizeResource(meta)
	for _, key := range []string{"tags", "sources"} {
		if entries := okfList(meta[key]); entries != nil {
			meta[key] = entries
			if key == "sources" {
				for _, entry := range entries {
					if fields, ok := entry.(map[string]any); ok {
						maps.DeleteFunc(fields, func(k string, _ any) bool { return k != "resource" && k != "title" })
						normalizeResource(fields)
					}
				}
			}
		}
	}
}

func mappingSlot(mapping *yaml.Node, key string) **yaml.Node {
	mapping = yamlValue(mapping)
	if mapping != nil && mapping.Kind == yaml.MappingNode {
		for i := 0; i < len(mapping.Content); i += 2 {
			if mapping.Content[i].Value == key {
				return &mapping.Content[i+1]
			}
		}
	}
	return nil
}

func mappingValue(mapping *yaml.Node, key string) *yaml.Node {
	if slot := mappingSlot(mapping, key); slot != nil {
		return yamlValue(*slot)
	}
	return nil
}

func keepUnownedFields(current, old *yaml.Node, owned func(string) bool) {
	old = yamlValue(old)
	if current == nil || old == nil || old.Kind != yaml.MappingNode {
		return
	}
	for i := 0; i < len(old.Content); i += 2 {
		key := old.Content[i]
		if !owned(key.Value) {
			current.Content = append(current.Content, key, old.Content[i+1])
		}
	}
}

func mergeSourceExtensions(from string, current, old *yaml.Node) {
	if current == nil || old == nil {
		return
	}
	entries := old.Content
	if old.Kind == yaml.MappingNode {
		entries = []*yaml.Node{old}
	}
	// Source order can change when evidence is added or filtered.
	byResource := make(map[string]*yaml.Node, len(entries))
	for _, entry := range entries {
		if resource := mappingValue(entry, "resource"); resource != nil {
			byResource[string(canonicalLink(from, []byte(resource.Value)))] = entry
		}
	}
	for _, entry := range current.Content {
		resource := mappingValue(entry, "resource")
		keepUnownedFields(entry, byResource[string(canonicalLink(from, []byte(resource.Value)))], func(key string) bool { return key == "resource" || key == "title" })
	}
}

// A bundle license may be an SPDX expression or a root-index-relative file.
// Carry the named license through the directory swap without carrying other
// documents from a previous, potentially broader export.
func preserveBundleLicense(staging string, previous *os.Root, index []byte) error {
	if !hasFrontmatter(index) {
		return nil
	}
	meta, _, err := parseMarkdownDocument(index)
	if err != nil {
		return err
	}
	license := okfString(meta["license"])
	if license == "" {
		return nil
	}
	ref, err := url.Parse(license)
	if err != nil || ref.Scheme != "" || ref.Host != "" || ref.Path == "" {
		return nil
	}
	rel := path.Clean(strings.TrimPrefix(ref.Path, "/"))
	if validateBundleRelPath(rel) != nil || strings.HasPrefix(rel, ".") || strings.Contains(rel, "/.") {
		return nil
	}
	data, err := previousDocument(previous, rel)
	if err != nil {
		return fmt.Errorf("preserve bundle license: %w", err)
	}
	if data == nil {
		return nil // An SPDX identifier normally has no file.
	}
	if strings.HasSuffix(rel, ".md") {
		// A concept or a generated index still belongs to its export filter.
		if path.Base(rel) == "index.md" || rel == "bundle.md" {
			return nil
		}
		if hasFrontmatter(data) {
			fm, _, err := parseMarkdownDocument(data)
			if err != nil {
				return err
			}
			if okfString(fm["type"]) != "" {
				return nil
			}
		}
	}
	target, err := safeJoin(staging, rel)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return err
	}
	return os.WriteFile(target, data, 0o644)
}
