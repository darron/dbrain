package okf

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/darron/dbrain/internal/vaultfs"
)

func TestInspectBundleReturnsOnlyAggregateValidation(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	writeInspectionManifest(t, dir, "2026-07-13T18:00:00Z", []ManifestConcept{{Path: "concepts/one.md", Title: "private title", SourceKey: "src:private"}})
	if err := os.MkdirAll(filepath.Join(dir, "concepts"), 0o755); err != nil {
		t.Fatalf("mkdir concepts: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "concepts", "one.md"), []byte("---\ntype: note\ntitle: Private\n---\n[missing](two.md)\n"), 0o600); err != nil {
		t.Fatalf("write concept: %v", err)
	}
	root := openInspectionRoot(t, dir)
	got, err := InspectBundle(context.Background(), root)
	if err != nil {
		t.Fatalf("InspectBundle: %v", err)
	}
	if !got.ManifestValid || got.ExportedAt != time.Date(2026, 7, 13, 18, 0, 0, 0, time.UTC) || got.DocumentCount != 1 || got.BrokenLinkCount != 1 || got.ValidationErrorCount != 0 || !got.TraversalComplete {
		t.Fatalf("unexpected inspection summary: %+v", got)
	}
	payload, err := json.Marshal(got)
	if err != nil {
		t.Fatalf("marshal summary: %v", err)
	}
	for _, private := range []string{"one.md", "private title", "src:private", "missing"} {
		if strings.Contains(string(payload), private) {
			t.Fatalf("aggregate summary leaked %q: %s", private, payload)
		}
	}
}

func TestInspectBundleClassifiesManifestAndTraversalFailures(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name    string
		prepare func(*testing.T, string)
	}{
		{name: "missing_manifest", prepare: func(t *testing.T, dir string) {}},
		{name: "invalid_manifest", prepare: func(t *testing.T, dir string) {
			if err := os.WriteFile(filepath.Join(dir, manifestFileName), []byte("{"), 0o600); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "missing_exported_at", prepare: func(t *testing.T, dir string) { writeInspectionManifest(t, dir, "", nil) }},
		{name: "absolute_manifest_path", prepare: func(t *testing.T, dir string) {
			writeInspectionManifest(t, dir, "2026-07-13T18:00:00Z", []ManifestConcept{{Path: "/etc/passwd"}})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			tc.prepare(t, dir)
			got, err := InspectBundle(context.Background(), openInspectionRoot(t, dir))
			if err != nil {
				t.Fatalf("InspectBundle: %v", err)
			}
			if got.ManifestValid || got.ValidationErrorCount == 0 {
				t.Fatalf("expected sanitized invalid summary, got %+v", got)
			}
		})
	}

	dir := t.TempDir()
	writeInspectionManifest(t, dir, "2026-07-13T18:00:00Z", nil)
	outside := filepath.Join(filepath.Dir(dir), "outside.md")
	if err := os.WriteFile(outside, []byte("outside"), 0o600); err != nil {
		t.Fatalf("write outside: %v", err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "escape.md")); err != nil {
		t.Fatalf("escaping symlink: %v", err)
	}
	got, err := InspectBundle(context.Background(), openInspectionRoot(t, dir))
	if err != nil {
		t.Fatalf("InspectBundle traversal: %v", err)
	}
	if got.TraversalComplete || got.ValidationErrorCount == 0 {
		t.Fatalf("expected traversal failure summary, got %+v", got)
	}
}

func TestValidateBundleAcceptsMissingManifestButRejectsUnreadableManifest(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name    string
		prepare func(t *testing.T, dir string)
	}{
		{name: "missing", prepare: func(*testing.T, string) {}},
		{name: "invalid", prepare: func(t *testing.T, dir string) {
			if err := os.WriteFile(filepath.Join(dir, manifestFileName), []byte(`{"private":"secret-value"`), 0o600); err != nil {
				t.Fatalf("write invalid manifest: %v", err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			tc.prepare(t, dir)

			validation, err := ValidateBundle(dir)
			if err != nil {
				t.Fatalf("ValidateBundle: %v", err)
			}
			if validation.Conformant != (tc.name == "missing") || (len(validation.Errors) == 0) != (tc.name == "missing") {
				t.Fatalf("unexpected validation result for %s manifest: %+v", tc.name, validation)
			}
			summary, err := InspectBundle(t.Context(), openInspectionRoot(t, dir))
			if err != nil {
				t.Fatalf("InspectBundle: %v", err)
			}
			payload, err := json.Marshal(summary)
			if err != nil {
				t.Fatalf("marshal inspection summary: %v", err)
			}
			if summary.ManifestValid || summary.ValidationErrorCount == 0 || strings.Contains(string(payload), "secret-value") || strings.Contains(string(payload), dir) {
				t.Fatalf("inspection summary was not sanitized aggregate evidence: %s", payload)
			}
		})
	}
}

func TestInspectBundleRejectsManifestPathThroughEscapingDirectorySymlink(t *testing.T) {
	t.Parallel()

	base := t.TempDir()
	dir := filepath.Join(base, "bundle")
	outside := filepath.Join(base, "outside")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir bundle: %v", err)
	}
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatalf("mkdir outside: %v", err)
	}
	if err := os.WriteFile(filepath.Join(outside, "concept.md"), []byte("---\ntype: note\n---\noutside\n"), 0o600); err != nil {
		t.Fatalf("write outside concept: %v", err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "escape")); err != nil {
		t.Fatalf("create escaping directory symlink: %v", err)
	}
	writeInspectionManifest(t, dir, "2026-07-13T18:00:00Z", []ManifestConcept{{Path: "escape/concept.md", Type: "note"}})

	root := openInspectionRoot(t, dir)
	got, err := InspectBundle(t.Context(), root)
	if err != nil {
		t.Fatalf("InspectBundle: %v", err)
	}
	if got.ManifestValid || got.TraversalComplete || got.ValidationErrorCount == 0 {
		t.Fatalf("escaping manifest concept path accepted: %+v", got)
	}

	validation, err := ValidateBundle(dir)
	if err != nil {
		t.Fatalf("ValidateBundle: %v", err)
	}
	if validation.Conformant {
		t.Fatalf("escaping manifest concept path was conformant: %+v", validation)
	}
}

func TestInspectBundleRejectsNonCanonicalManifestConceptPaths(t *testing.T) {
	t.Parallel()

	for _, conceptPath := range []string{
		"index.md",
		"log.md",
		".",
		"concepts/not-markdown.txt",
		"concepts/../concept.md",
	} {
		conceptPath := conceptPath
		t.Run(conceptPath, func(t *testing.T) {
			dir := t.TempDir()
			targetPath := conceptPath
			if conceptPath == "concepts/../concept.md" {
				targetPath = "concept.md"
			}
			if conceptPath != "." {
				fullTarget := filepath.Join(dir, filepath.FromSlash(targetPath))
				if err := os.MkdirAll(filepath.Dir(fullTarget), 0o755); err != nil {
					t.Fatalf("mkdir target parent: %v", err)
				}
				if err := os.WriteFile(fullTarget, []byte("---\ntype: note\n---\ninvalid manifest target\n"), 0o600); err != nil {
					t.Fatalf("write invalid target: %v", err)
				}
			}
			writeInspectionManifest(t, dir, "2026-07-13T18:00:00Z", []ManifestConcept{{Path: conceptPath, Type: "note"}})
			got, err := InspectBundle(t.Context(), openInspectionRoot(t, dir))
			if err != nil {
				t.Fatalf("InspectBundle: %v", err)
			}
			if got.ManifestValid || got.ValidationErrorCount == 0 {
				t.Fatalf("non-canonical manifest path %q accepted: %+v", conceptPath, got)
			}
		})
	}
}

func TestInspectBundleRejectsDuplicateManifestConceptPaths(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "concepts"), 0o755); err != nil {
		t.Fatalf("mkdir concepts: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "concepts", "one.md"), []byte("---\ntype: note\n---\none\n"), 0o600); err != nil {
		t.Fatalf("write concept: %v", err)
	}
	writeInspectionManifest(t, dir, "2026-07-13T18:00:00Z", []ManifestConcept{
		{Path: "concepts/one.md", Type: "note"},
		{Path: "concepts/ONE.md", Type: "note"},
	})

	got, err := InspectBundle(t.Context(), openInspectionRoot(t, dir))
	if err != nil {
		t.Fatalf("InspectBundle: %v", err)
	}
	if got.ManifestValid || got.ValidationErrorCount == 0 {
		t.Fatalf("duplicate manifest concept path accepted: %+v", got)
	}
}

func TestInspectBundleRejectsNonRegularManifestConceptTarget(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "concepts", "directory.md"), 0o755); err != nil {
		t.Fatalf("mkdir concept target: %v", err)
	}
	writeInspectionManifest(t, dir, "2026-07-13T18:00:00Z", []ManifestConcept{{Path: "concepts/directory.md", Type: "note"}})

	got, err := InspectBundle(t.Context(), openInspectionRoot(t, dir))
	if err != nil {
		t.Fatalf("InspectBundle: %v", err)
	}
	if got.ManifestValid || got.ValidationErrorCount == 0 {
		t.Fatalf("non-regular manifest concept target accepted: %+v", got)
	}
}

func TestInspectBundleValidatesManifestIdentity(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name      string
		version   string
		profile   string
		wantValid bool
	}{
		{name: "legacy_private", version: "0.1", profile: ProfilePrivate, wantValid: true},
		{name: "current_private", version: "0.2", profile: ProfilePrivate, wantValid: true},
		{name: "missing_version", version: "", profile: ProfilePrivate},
		{name: "unsupported_version", version: "9.9", profile: ProfilePrivate},
		{name: "missing_profile", version: "0.1", profile: ""},
		{name: "unsupported_profile", version: "0.1", profile: "public"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			payload, err := json.Marshal(Manifest{
				OKFVersion: tc.version,
				Profile:    tc.profile,
				ExportedAt: "2026-07-13T18:00:00Z",
			})
			if err != nil {
				t.Fatalf("marshal manifest: %v", err)
			}
			if err := os.WriteFile(filepath.Join(dir, manifestFileName), payload, 0o600); err != nil {
				t.Fatalf("write manifest: %v", err)
			}

			got, err := InspectBundle(t.Context(), openInspectionRoot(t, dir))
			if err != nil {
				t.Fatalf("InspectBundle: %v", err)
			}
			if got.ManifestValid != tc.wantValid {
				t.Fatalf("ManifestValid = %t, want %t: %+v", got.ManifestValid, tc.wantValid, got)
			}
			validation, err := ValidateBundle(dir)
			if err != nil {
				t.Fatalf("ValidateBundle: %v", err)
			}
			if validation.Conformant != tc.wantValid {
				t.Fatalf("Conformant = %t, want %t: %+v", validation.Conformant, tc.wantValid, validation)
			}
		})
	}
}

func TestValidateBundleAllowsMetadataOnlyOnRootIndex(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	writeInspectionManifestVersion(t, dir, "0.2", "2026-07-13T18:00:00Z", nil)
	if err := os.WriteFile(filepath.Join(dir, "index.md"), []byte("---\nokf_version: \"0.2\"\n---\n# Index\n"), 0o600); err != nil {
		t.Fatalf("write root index: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "nested"), 0o755); err != nil {
		t.Fatalf("mkdir nested: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "nested", "index.md"), []byte("# Nested Index\n"), 0o600); err != nil {
		t.Fatalf("write nested index: %v", err)
	}

	result, err := ValidateBundle(dir)
	if err != nil {
		t.Fatalf("ValidateBundle: %v", err)
	}
	if !result.Conformant {
		t.Fatalf("root version frontmatter rejected: %+v", result)
	}

	if err := os.WriteFile(filepath.Join(dir, "nested", "index.md"), []byte("---\nokf_version: \"0.2\"\n---\n# Nested Index\n"), 0o600); err != nil {
		t.Fatalf("write nested version frontmatter: %v", err)
	}
	result, err = ValidateBundle(dir)
	if err != nil {
		t.Fatalf("ValidateBundle nested: %v", err)
	}
	if result.Conformant {
		t.Fatalf("nested index frontmatter accepted: %+v", result)
	}

	if err := os.WriteFile(filepath.Join(dir, "nested", "index.md"), []byte("# Nested Index\n"), 0o600); err != nil {
		t.Fatalf("restore nested index: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "index.md"), []byte("---\nokf_version: \"0.1\"\n---\n# Index\n"), 0o600); err != nil {
		t.Fatalf("write mismatched root version: %v", err)
	}
	result, err = ValidateBundle(dir)
	if err != nil {
		t.Fatalf("ValidateBundle mismatch: %v", err)
	}
	if result.Conformant {
		t.Fatalf("root index and manifest version mismatch accepted: %+v", result)
	}

	if err := os.WriteFile(filepath.Join(dir, "index.md"), []byte("---\nokf_version: \"0.2\"\ntype: Index\n---\n# Index\n"), 0o600); err != nil {
		t.Fatalf("write root index with extra frontmatter: %v", err)
	}
	result, err = ValidateBundle(dir)
	if err != nil {
		t.Fatalf("ValidateBundle extra root metadata: %v", err)
	}
	if !result.Conformant || result.Concepts != 0 {
		t.Fatalf("root index metadata should not create a concept: %+v", result)
	}
}

func TestValidateBundleAcceptsRootRelativeAndBrokenConceptLinks(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	writeInspectionManifestVersion(t, dir, "0.2", "2026-07-13T18:00:00Z", []ManifestConcept{
		{Path: "concepts/one.md", Type: "Thing"},
		{Path: "concepts/two.md", Type: "Thing"},
	})
	if err := os.MkdirAll(filepath.Join(dir, "concepts"), 0o755); err != nil {
		t.Fatalf("mkdir concepts: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "concepts", "one.md"), []byte("---\ntype: Thing\n---\n[Root relative](/concepts/two.md)\n[Missing](/concepts/missing.md)\n"), 0o600); err != nil {
		t.Fatalf("write first concept: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "concepts", "two.md"), []byte("---\ntype: Thing\n---\n# Two\n"), 0o600); err != nil {
		t.Fatalf("write second concept: %v", err)
	}

	result, err := ValidateBundle(dir)
	if err != nil {
		t.Fatalf("ValidateBundle: %v", err)
	}
	if !result.Conformant || result.BrokenInternalLinks != 1 || len(result.Errors) != 0 {
		t.Fatalf("root-relative or broken links rejected a v0.2 bundle: %+v", result)
	}
}

func TestInspectBundleRejectsNamedPipeManifestTargetWithoutBlocking(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	if err := syscall.Mkfifo(filepath.Join(dir, "pipe.md"), 0o600); err != nil {
		t.Fatalf("mkfifo: %v", err)
	}
	writeInspectionManifest(t, dir, "2026-07-13T18:00:00Z", []ManifestConcept{{Path: "pipe.md", Type: "note"}})
	got := inspectBundleWithin(t, openInspectionRoot(t, dir))
	if got.ManifestValid || got.ValidationErrorCount == 0 {
		t.Fatalf("named-pipe manifest target accepted: %+v", got)
	}
}

func TestInspectBundleRejectsUnlistedNamedPipeMarkdownWithoutBlocking(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	if err := syscall.Mkfifo(filepath.Join(dir, "unlisted.md"), 0o600); err != nil {
		t.Fatalf("mkfifo: %v", err)
	}
	writeInspectionManifest(t, dir, "2026-07-13T18:00:00Z", nil)
	got := inspectBundleWithin(t, openInspectionRoot(t, dir))
	if got.TraversalComplete || got.ValidationErrorCount == 0 {
		t.Fatalf("unlisted named-pipe Markdown entry accepted: %+v", got)
	}
}

func TestInspectBundleRejectsNamedPipeManifestWithoutBlocking(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	if err := syscall.Mkfifo(filepath.Join(dir, manifestFileName), 0o600); err != nil {
		t.Fatalf("mkfifo manifest: %v", err)
	}
	root := openInspectionRoot(t, dir)
	type result struct {
		summary    InspectionSummary
		validation ValidationResult
		err        error
	}
	done := make(chan result, 1)
	go func() {
		summary, validation, err := inspectBundleDetailed(t.Context(), root, true)
		done <- result{summary: summary, validation: validation, err: err}
	}()
	select {
	case got := <-done:
		if got.err != nil {
			t.Fatalf("inspectBundleDetailed: %v", got.err)
		}
		if got.summary.ManifestValid || got.summary.ValidationErrorCount == 0 || got.validation.Conformant {
			t.Fatalf("named-pipe manifest accepted: summary=%+v validation=%+v", got.summary, got.validation)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("InspectBundle blocked reading a named-pipe manifest")
	}
}

func inspectBundleWithin(t *testing.T, root *vaultfs.Root) InspectionSummary {
	t.Helper()
	type result struct {
		summary InspectionSummary
		err     error
	}
	done := make(chan result, 1)
	go func() {
		summary, err := InspectBundle(t.Context(), root)
		done <- result{summary: summary, err: err}
	}()
	select {
	case got := <-done:
		if got.err != nil {
			t.Fatalf("InspectBundle: %v", got.err)
		}
		return got.summary
	case <-time.After(500 * time.Millisecond):
		t.Fatal("InspectBundle blocked opening a named pipe")
		return InspectionSummary{}
	}
}

func openInspectionRoot(t *testing.T, dir string) *vaultfs.Root {
	t.Helper()
	root, err := vaultfs.Open(dir)
	if err != nil {
		t.Fatalf("vaultfs.Open: %v", err)
	}
	t.Cleanup(func() { _ = root.Close() })
	return root
}

func writeInspectionManifest(t *testing.T, dir string, exportedAt string, concepts []ManifestConcept) {
	t.Helper()
	writeInspectionManifestVersion(t, dir, OKFVersion, exportedAt, concepts)
}

func writeInspectionManifestVersion(t *testing.T, dir, version, exportedAt string, concepts []ManifestConcept) {
	t.Helper()
	payload, err := json.Marshal(Manifest{OKFVersion: version, Profile: ProfilePrivate, ExportedAt: exportedAt, Concepts: concepts})
	if err != nil {
		t.Fatalf("marshal manifest: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, manifestFileName), payload, 0o600); err != nil {
		t.Fatalf("write manifest: %v", err)
	}
}

func TestValidatePortableOKF(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		version string
		broken  int
	}{
		{"0.3", 2},
		{"0.2", 1},
		{"", 1},
		{"0.4", 2},
	} {
		t.Run("version_"+tc.version, func(t *testing.T) {
			dir := t.TempDir()
			rootIndex := "# Index\n"
			if tc.version != "" {
				rootIndex = "---\r\nokf_version: \"" + tc.version + "\"\r\ntitle: Knowledge\r\nlicense: MIT\r\nx-owner: me\r\n---\r\n# Index\r\n"
			}
			for rel, content := range map[string]string{
				"index.md":       rootIndex,
				"README.md":      "# Read me\n",
				"AGENTS.md":      "---\nname: agent\n---",
				".git/broken.md": "---\nbroken: [",
				".hidden.md":     "---\nwrong root file",
				"topic/a.md": "---\ntype: Unknown Type\nverified: {by: 'team:editors', at: 2026-10-01}\n" +
					"executor: {resource: ../assets/run.py}\nsources: {resource: 'all queries in my project'}\n" +
					"computation: assets/run.py\ntags: big, small\nresource: /assets/data%20set.txt\n" +
					"parameters: {name: x, type: string}\nattester: {resource: /assets/missing.py}\n---\n" +
					"[data][id]\n\n[id]: ../assets/data%20set.txt\n\n\u0060[code](example.md)\u0060\n" +
					"[outside](../../private.md)\n\n[asset dir](../assets/)\n",
				"assets/run.py":       "",
				"assets/data set.txt": "",
			} {
				full := filepath.Join(dir, rel)
				if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(full, []byte(content), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			result, err := ValidateBundle(dir)
			if err != nil {
				t.Fatal(err)
			}
			if !result.Conformant || result.Concepts != 1 || result.Indexes != 1 || result.BrokenInternalLinks != tc.broken {
				t.Fatalf("portable bundle validation: %+v", result)
			}
			for _, expected := range []string{"README.md", "AGENTS.md", "missing.py"} {
				if !strings.Contains(strings.Join(result.Warnings, "\n"), expected) {
					t.Errorf("missing warning mentioning %s: %v", expected, result.Warnings)
				}
			}
		})
	}
}

func TestValidateMalformedOptionalEntriesStayWarnings(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "one.md"), []byte("---\ntype: Reference\ngenerated: {at: today}\nverified: {by: 'human:someone', at: yesterday}\nsources: {title: missing}\nparameters: {type: number}\nstale_after: someday\n---"), 0o600); err != nil {
		t.Fatal(err)
	}
	result, err := ValidateBundle(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !result.Conformant || result.Concepts != 1 {
		t.Fatalf("invalid result: %+v", result)
	}
	for _, expected := range []string{"generated", "verified", "sources", "parameters", "stale_after"} {
		if !strings.Contains(strings.Join(result.Warnings, "\n"), expected) {
			t.Errorf("missing warning about %s: %v", expected, result.Warnings)
		}
	}
}

func TestValidateFrontmatterSyntaxAndLogDates(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		path, content string
		valid         bool
	}{
		{"readme.md", "---\nnull\n---", false},
		{"note.md", "---\n- entry\n---", false},
		{"note.md", "---\ntype: Thing\nextra: { a: 1, a: 2 }\n---", false},
		{"note.md", "---\ntype: Thing\n--- # another YAML document\nignored: true\n---", false},
		{"log.md", "# History\n\n## 2026-10-05\n- edited\n", true},
		{"log.md", "# History\n\n## 2026-10-05\n- edited\n\n## 2026-10-04\n- created\n", true},
		{"log.md", "# History\n\n## 2026-10-04\n- created\n\n## 2026-10-05\n- edited\n", false},
		{"log.md", "# History\n\n## last Tuesday\n- edited\n", false},
	} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, tc.path), []byte(tc.content), 0o600); err != nil {
			t.Fatal(err)
		}
		result, err := ValidateBundle(dir)
		if err != nil {
			t.Fatal(err)
		}
		if result.Conformant != tc.valid {
			t.Errorf("unexpected conformance for %q: %+v", tc.content, result)
		}
	}
}

func TestParseMarkdownDocumentKeepsTimestampSpelling(t *testing.T) {
	meta, body, err := parseMarkdownDocument([]byte("---\r\ntype: Data\r\nstale_after: 2026-09-03 10:00:00\r\nx-owner: 2026-09-01\r\n---\r\nbody\r\n"))
	if err != nil || meta["stale_after"] != "2026-09-03 10:00:00" || meta["x-owner"] != "2026-09-01" || body != "body\r\n" {
		t.Fatalf("frontmatter and exact body: %#v, %q, %v", meta, body, err)
	}
}

func TestPortableBundleSkipsEscapingSymlinks(t *testing.T) {
	dir := t.TempDir()
	outside := filepath.Join(t.TempDir(), "private.md")
	if err := os.WriteFile(outside, []byte("---\nbad: ["), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "external.md")); err != nil {
		t.Fatal(err)
	}
	result, err := ValidateBundle(dir)
	if err != nil || !result.Conformant || result.Concepts != 0 {
		t.Fatalf("portable validation should skip external symlinks: %+v, %v", result, err)
	}
}
