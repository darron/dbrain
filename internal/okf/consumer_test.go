package okf

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestConceptSignals(t *testing.T) {
	now := time.Date(2026, 11, 28, 0, 0, 0, 0, time.UTC)
	tests := []struct {
		name        string
		fields      string
		version     string
		trust       string
		status      string
		freshness   string
		replacement string
	}{
		{name: "absent", trust: "unverified", status: "stable", freshness: "unspecified"},
		{name: "history and team", fields: "generated: {by: dbrain/dev, at: 2026-11-27T23:00:00Z}\nverified:\n  - {by: 'human:user', at: '2026-11-27'}\n  - {by: 'team:editors', at: '2026-11-28T00:00:00+01:00'}\nstatus: deprecated\nsuperseded_by: ../new.md\nstale_after: 2026-11-28", trust: "machine-confirmed", status: "deprecated", freshness: "stale", replacement: "../new.md"},
		{name: "equal current person", fields: "generated: {by: agent/1, at: '2026-11-28'}\nverified: {by: 'human:Jane Doe', at: 2026-11-28}\nstatus: emerging\nstale_after: tomorrow", trust: "human-reviewed", status: "emerging", freshness: "malformed"},
		{name: "bare event with unknown scheme", fields: "verified: {by: 'service:quality', at: '2026-11-27'}\nstale_after: '2026-11-29'", trust: "machine-confirmed", status: "stable", freshness: "fresh"},
		{name: "incomplete events", fields: "verified: [{by: 'human:me'}, {at: 2026-11-28}, {by: 'human:', at: 2026-11-28}, {by: 'human:me', at: noon}]\nstatus: null\nstale_after: []", trust: "unverified", status: "stable", freshness: "unspecified"},
		{name: "invalid generation time", fields: "generated: {by: tool/version, at: noon}\nverified: {by: 'human:me', at: 2026-11-28}", trust: "unverified", status: "stable", freshness: "unspecified"},
		{name: "legacy timestamp", version: "0.1", fields: "timestamp: 2026-11-27\nverified: {by: 'human:me', at: 2026-11-26}", trust: "unverified", status: "stable", freshness: "unspecified"},
		{name: "v0.3 ignores legacy timestamp", version: "0.3", fields: "timestamp: 2026-11-27\nverified: {by: 'human:me', at: 2026-11-26}", trust: "human-reviewed", status: "stable", freshness: "unspecified"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			meta, _, err := parseMarkdownDocument([]byte("---\ntype: example\n" + tc.fields + "\n---\n"))
			if err != nil {
				t.Fatal(err)
			}
			signals := conceptSignals(meta, tc.version, now)
			want := ConceptSignals{TrustTier: tc.trust, Status: tc.status, Freshness: tc.freshness, SupersededBy: tc.replacement}
			if signals != want {
				t.Errorf("concept signals = %+v, want %+v", signals, want)
			}
		})
	}
}

func TestOKFTimestampUsesRFC3339(t *testing.T) {
	for _, value := range []string{"2026-02-30", "2026-11-28T00:00:00", "2026-11-28T00:00:00,5Z", "2026-11-28T00:00:00+24:30", "2026-11-28T00:00:00+10:60", "2026-11-28T1:02:03Z"} {
		// Native YAML timestamps and quoted timestamps must follow the same rules.
		for _, yamlValue := range []string{value, "'" + value + "'"} {
			meta, _, err := parseMarkdownDocument([]byte("---\ntype: note\nstale_after: " + yamlValue + "\n---\n"))
			if err != nil {
				t.Fatal(err)
			}
			if _, ok := okfTimestamp(meta["stale_after"]); ok {
				t.Errorf("accepted malformed timestamp %q", yamlValue)
			}
		}
	}
	at, ok := okfTimestamp("2026-11-28t01:02:03.456z")
	if !ok || at.Format(time.RFC3339Nano) != "2026-11-28T01:02:03.456Z" {
		t.Errorf("lowercase UTC timestamp = %v, %v", at, ok)
	}
}

func TestBundleReadersUseOnlyConfinedConcepts(t *testing.T) {
	dir := t.TempDir()
	const data = "---\ntype: Unknown type\nverified: {by: 'team:review', at: '2026-11-20'}\n---\n"
	outside := filepath.Join(t.TempDir(), "private.md")
	if err := os.WriteFile(outside, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "escape.md")); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{
		manifestFileName: `{"okf_version":"0.2","concepts":[{"path":"escape.md"},{"path":"good.md"},{"path":"index.md"},{"path":"untyped.md"}]}`,
		"good.md":        data,
		"index.md":       data,
		"untyped.md":     "# Untyped",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	results, err := SearchBundle(dir, "", 20)
	if err != nil || len(results) != 1 || results[0].Title != "good" || results[0].TrustTier != "machine-confirmed" {
		t.Fatalf("SearchBundle = %+v, %v", results, err)
	}
	for _, name := range []string{"escape.md", "index.md", "untyped.md"} {
		if _, err := GetBundleConcept(dir, name); err == nil {
			t.Errorf("GetBundleConcept unexpectedly returned %s", name)
		}
	}
}

func TestBundleReadersResolveReplacementPath(t *testing.T) {
	tests := []struct {
		name, version, ref string
		local, root, want  string
	}{
		{name: "v0.3 file relative", version: "0.3", ref: "new%20one.md#section", local: "concept", root: "concept", want: "dir/new one.md"},
		{name: "v0.3 root relative", version: "0.3", ref: "/new%20one.md", local: "concept", root: "concept", want: "new one.md"},
		{name: "v0.3 no fallback", version: "0.3", ref: "new%20one.md", root: "concept"},
		{name: "legacy file first", version: "0.2", ref: "new%20one.md", local: "concept", root: "concept", want: "dir/new one.md"},
		{name: "legacy root fallback", version: "0.1", ref: "new%20one.md", root: "concept", want: "new one.md"},
		{name: "unversioned root fallback", ref: "new%20one.md", root: "concept", want: "new one.md"},
		{name: "existing unlisted shadow", version: "0.2", ref: "new%20one.md", local: "unlisted", root: "concept"},
		{name: "existing untyped shadow", version: "0.2", ref: "new%20one.md", local: "untyped", root: "concept"},
		{name: "dangling manifest entry", version: "0.3", ref: "new%20one.md", local: "missing"},
		{name: "external", version: "0.3", ref: "https://example.org/new.md"},
		{name: "parent traversal", version: "0.2", ref: "../../new%20one.md", root: "concept"},
		{name: "escaping symlink", version: "0.2", ref: "new%20one.md", local: "symlink", root: "concept"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.Mkdir(filepath.Join(dir, "dir"), 0o700); err != nil {
				t.Fatal(err)
			}
			write := func(rel, data string) {
				t.Helper()
				if err := os.WriteFile(filepath.Join(dir, rel), []byte(data), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			manifest := Manifest{OKFVersion: tc.version, Concepts: []ManifestConcept{{Path: "dir/old.md"}}}
			write("dir/old.md", "---\ntype: Old\nstatus: deprecated\nsuperseded_by: '"+tc.ref+"'\n---\n")
			for rel, kind := range map[string]string{"dir/new one.md": tc.local, "new one.md": tc.root} {
				const typed = "---\ntype: Replacement\n---\n"
				if kind == "" {
					continue
				}
				if kind != "unlisted" {
					manifest.Concepts = append(manifest.Concepts, ManifestConcept{Path: rel})
				}
				switch kind {
				case "missing":
				case "untyped":
					write(rel, "# Read me")
				case "symlink":
					outside := filepath.Join(t.TempDir(), "any.md")
					if err := os.WriteFile(outside, []byte(typed), 0o600); err != nil {
						t.Fatal(err)
					}
					if err := os.Symlink(outside, filepath.Join(dir, rel)); err != nil {
						t.Fatal(err)
					}
				default:
					write(rel, typed)
				}
			}
			manifestJSON, err := json.Marshal(manifest)
			if err != nil {
				t.Fatal(err)
			}
			write(manifestFileName, string(manifestJSON))
			got, err := GetBundleConcept(dir, "dir/old.md")
			if err != nil || got.Path != "dir/old.md" || got.SupersededBy != tc.ref || got.ReplacementPath != tc.want {
				t.Fatalf("GetBundleConcept returned %+v, %v; want replacement %q", got, err, tc.want)
			}
			results, err := SearchBundle(dir, "deprecated", 1)
			if err != nil || len(results) != 1 || results[0].ReplacementPath != tc.want {
				t.Fatalf("SearchBundle returned %+v, %v; want replacement %q", results, err, tc.want)
			}
			if tc.want != "" {
				replacement, err := GetBundleConcept(dir, got.ReplacementPath)
				if err != nil || replacement.Type != "Replacement" {
					t.Fatalf("read replacement returned %+v, %v", replacement, err)
				}
			}
		})
	}
}

func TestSearchBundleUsesCurrentConceptMetadata(t *testing.T) {
	dir := t.TempDir()
	writeInspectionManifest(t, dir, "2026-11-28T00:00:00Z", []ManifestConcept{{Path: "metric.md", Title: "Retired label"}})
	body := "---\ntype: Metric\ntitle: >-\n  Updated\n  label\n---\n"
	if err := os.WriteFile(filepath.Join(dir, "metric.md"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	for query, want := range map[string]int{"retired label": 0, "updated label": 1} {
		results, err := SearchBundle(dir, query, 10)
		if err != nil || len(results) != want {
			t.Errorf("SearchBundle(%q) = %+v, %v; want %d results", query, results, err, want)
		}
	}
}

func TestSearchBundleMatchesDecodedYAMLAndFilename(t *testing.T) {
	dir := t.TempDir()
	writeInspectionManifest(t, dir, "2026-11-28T00:00:00Z", []ManifestConcept{{Path: "metric.md"}})
	if err := os.WriteFile(filepath.Join(dir, "metric.md"), []byte("---\ntype: Reference\ndescription: \"\\x58\\x59\\x5a\"\n---\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{"xyz", "metric"} {
		results, err := SearchBundle(dir, query, 10)
		if err != nil || len(results) != 1 {
			t.Errorf("SearchBundle(%q) = %+v, %v", query, results, err)
		}
	}
}

func TestSearchSnippetUsesCharacterOffsets(t *testing.T) {
	// Lowercase Ⱥ is ⱥ, which occupies one more UTF-8 byte.
	input := strings.Repeat("Ⱥ", 250) + "needle" + strings.Repeat("界", 160)
	want := "..." + strings.Repeat("Ⱥ", 100) + "needle" + strings.Repeat("界", 140) + "..."
	if got := snippetForQuery(input, "needle"); got != want {
		t.Errorf("snippet = %q, want %q", got, want)
	}
}
