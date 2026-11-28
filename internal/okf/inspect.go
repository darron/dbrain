package okf

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/darron/dbrain/internal/vaultfs"
)

type InspectionSummary struct {
	ManifestValid        bool      `json:"manifest_valid"`
	ExportedAt           time.Time `json:"exported_at"`
	DocumentCount        int       `json:"document_count"`
	BrokenLinkCount      int       `json:"broken_link_count"`
	ValidationErrorCount int       `json:"validation_error_count"`
	TraversalComplete    bool      `json:"traversal_complete"`
}

func InspectBundle(ctx context.Context, root *vaultfs.Root) (InspectionSummary, error) {
	summary, _, err := inspectBundleDetailed(ctx, root, true)
	return summary, err
}

// InspectManifest reads and validates only the bundle manifest. It deliberately
// does not inspect, open, or traverse any Markdown concept target.
func InspectManifest(ctx context.Context, root *vaultfs.Root) (InspectionSummary, error) {
	if root == nil {
		return InspectionSummary{}, fmt.Errorf("bundle root is required")
	}
	if err := ctx.Err(); err != nil {
		return InspectionSummary{}, err
	}
	_, summary, _ := inspectManifest(root, true, false)
	return summary, nil
}

// A dbrain export has a private manifest. Portable OKF bundles do not need one.
func inspectManifest(root *vaultfs.Root, required, checkTargets bool) (*Manifest, InspectionSummary, []string) {
	summary := InspectionSummary{TraversalComplete: checkTargets}
	var issues []string
	data, err := readRegularBundleFile(root, manifestFileName)
	if err != nil {
		var logicalErr *vaultfs.LogicalFileError
		if !required && errors.As(err, &logicalErr) && logicalErr.Code == "missing" {
			return nil, summary, nil
		}
		summary.ValidationErrorCount = 1
		return nil, summary, []string{"manifest is missing or unreadable"}
	}
	var manifest Manifest
	if err := json.Unmarshal(data, &manifest); err != nil {
		summary.ValidationErrorCount = 1
		return nil, summary, []string{"manifest is invalid"}
	}
	exportedAt, err := time.Parse(time.RFC3339, strings.TrimSpace(manifest.ExportedAt))
	if err != nil || exportedAt.IsZero() {
		issues = append(issues, "manifest exported_at is missing or invalid")
	} else {
		summary.ExportedAt = exportedAt.UTC()
	}
	if !isSupportedOKFVersion(manifest.OKFVersion) {
		issues = append(issues, "manifest okf_version is missing or unsupported")
	}
	if manifest.Profile != ProfilePrivate {
		issues = append(issues, "manifest profile is missing or unsupported")
	}
	seenManifestPaths := make(map[string]struct{}, len(manifest.Concepts))
	for _, concept := range manifest.Concepts {
		if err := ValidateConceptPath(concept.Path); err != nil {
			issues = append(issues, "manifest contains an invalid concept path")
			continue
		}
		collisionKey := manifestCollisionKey(concept.Path)
		if _, duplicate := seenManifestPaths[collisionKey]; duplicate {
			issues = append(issues, "manifest contains a duplicate concept path")
			continue
		}
		seenManifestPaths[collisionKey] = struct{}{}
		if !checkTargets {
			continue
		}
		metadata, inspectErr := root.Inspect(concept.Path)
		if inspectErr != nil {
			issues = append(issues, "manifest concept path is missing, unreadable, or outside the bundle")
			var logicalErr *vaultfs.LogicalFileError
			if !errors.As(inspectErr, &logicalErr) || logicalErr.Code != "missing" {
				summary.TraversalComplete = false
			}
			continue
		}
		if !metadata.Regular {
			issues = append(issues, "manifest concept target is not a regular file")
		}
	}
	summary.ManifestValid = len(issues) == 0
	summary.ValidationErrorCount = len(issues)
	summary.DocumentCount = len(manifest.Concepts)
	return &manifest, summary, issues
}

func inspectBundleDetailed(ctx context.Context, root *vaultfs.Root, requireManifest bool) (InspectionSummary, ValidationResult, error) {
	if root == nil {
		return InspectionSummary{}, ValidationResult{}, fmt.Errorf("bundle root is required")
	}
	if err := ctx.Err(); err != nil {
		return InspectionSummary{}, ValidationResult{}, err
	}
	manifest, summary, issues := inspectManifest(root, requireManifest, true)
	result := ValidationResult{Errors: issues}
	summary.DocumentCount = 0
	if manifest == nil && len(issues) > 0 {
		return summary, result, nil
	}
	files, existing, traversalErrors, err := walkBundleMarkdown(ctx, root, manifest != nil)
	if err != nil {
		return InspectionSummary{}, ValidationResult{}, err
	}
	if traversalErrors > 0 {
		summary.TraversalComplete = false
		for range traversalErrors {
			result.Errors = append(result.Errors, "bundle entry is unreadable or outside the bundle")
		}
	}
	links := bundleLinks{existing: existing, omitted: make(map[string]bool), legacy: true}
	listed := make(map[string]bool)
	if manifest != nil {
		result.OmittedByFilterLinks = len(manifest.OmittedLinks)
		for _, link := range manifest.OmittedLinks {
			links.omitted[path.Clean(link.FromPath)+"->"+path.Clean(link.TargetPath)] = true
		}
		for _, concept := range manifest.Concepts {
			listed[concept.Path] = true
		}
	}
	// Read bundle-level resolution rules before checking any concept.
	if index := slices.Index(files, "index.md"); index > 0 {
		copy(files[1:index+1], files[:index])
		files[0] = "index.md"
	}
	for _, rel := range files {
		if err := ctx.Err(); err != nil {
			return InspectionSummary{}, ValidationResult{}, err
		}
		data, err := root.ReadFile(rel)
		if err != nil {
			summary.TraversalComplete = false
			addValidationError(&result, rel, "unreadable or outside bundle")
			continue
		}
		if !utf8.Valid(data) {
			addValidationError(&result, rel, "invalid UTF-8")
			continue
		}
		base := path.Base(rel)
		if base == "index.md" {
			result.Indexes++
		}
		var meta map[string]any
		body := string(data)
		if hasFrontmatter(data) {
			meta, body, err = parseMarkdownDocument(data)
			if err != nil {
				addValidationError(&result, rel, err.Error())
				continue
			}
		}
		switch {
		case rel == "index.md":
			version := okfString(meta["okf_version"])
			links.legacy = version == "" || version == "0.1" || version == "0.2"
			if !okfAbsent(meta["okf_version"]) && !isSupportedOKFVersion(version) {
				result.Warnings = append(result.Warnings, rel+": unknown or malformed okf_version")
				links.legacy = false
			}
			if version != "" && manifest != nil && version != manifest.OKFVersion {
				addValidationError(&result, rel, "okf_version differs from the dbrain manifest")
			}
			// SPDX expressions have no slash. A slash identifies a license file.
			if license := okfString(meta["license"]); strings.Contains(license, "/") {
				links.check(&result, rel, license, true)
			}
		case base == "index.md" || base == "log.md":
			if meta != nil {
				addValidationError(&result, rel, "reserved index/log file must not contain frontmatter")
			}
		default:
			kind := okfString(meta["type"])
			if kind == "" {
				if listed[rel] {
					addValidationError(&result, rel, "manifest concept lacks a non-empty type")
				} else {
					result.Warnings = append(result.Warnings, rel+": skipped Markdown without a non-empty type")
				}
				continue
			}
			result.Concepts++
			result.Documents = append(result.Documents, ValidationDocument{Path: rel, Type: kind, Title: okfString(meta["title"])})
			links.checkFrontmatter(&result, rel, meta)
		}
		links.checkBody(&result, rel, stripValidationSkippedRanges(body))
	}
	summary.ValidationErrorCount = len(result.Errors)
	summary.DocumentCount = result.Concepts
	summary.BrokenLinkCount = result.BrokenInternalLinks
	result.Conformant = summary.TraversalComplete && summary.ValidationErrorCount == 0
	return summary, result, nil
}

func isSupportedOKFVersion(version string) bool {
	switch strings.TrimSpace(version) {
	case legacyOKFVersion, "0.2", OKFVersion:
		return true
	default:
		return false
	}
}

func walkBundleMarkdown(ctx context.Context, root *vaultfs.Root, dbrainExport bool) ([]string, map[string]bool, int, error) {
	var files []string
	existing := map[string]bool{".": true}
	errorsCount := 0
	var walk func(string) error
	walk = func(dir string) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		opened, err := root.Open(dir)
		if err != nil {
			errorsCount++
			return nil
		}
		entries, err := opened.ReadDir(-1)
		_ = opened.Close()
		if err != nil {
			errorsCount++
			return nil
		}
		for _, entry := range entries {
			if strings.HasPrefix(entry.Name(), ".") {
				continue
			}
			rel := entry.Name()
			if dir != "." {
				rel = path.Join(dir, rel)
			}
			if entry.Type()&fs.ModeSymlink != 0 {
				metadata, err := root.Inspect(rel)
				if err != nil || !metadata.Regular {
					// Portable bundles may contain symlinks to external resources.
					// Skip those targets. A private dbrain export additionally
					// checks that every entry is part of its confined snapshot.
					if dbrainExport {
						errorsCount++
					}
					continue
				}
			}
			existing[rel] = true
			if entry.IsDir() {
				if err := walk(rel); err != nil {
					return err
				}
				continue
			}
			if path.Ext(entry.Name()) == ".md" {
				metadata, inspectErr := root.Inspect(rel)
				if inspectErr != nil || !metadata.Regular {
					errorsCount++
					continue
				}
				files = append(files, rel)
			}
		}
		return nil
	}
	if err := walk("."); err != nil {
		return nil, nil, 0, err
	}
	sort.Strings(files)
	return files, existing, errorsCount, nil
}
