package okf

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/darron/dbrain/internal/config"
	"github.com/darron/dbrain/internal/model"
	"github.com/darron/dbrain/internal/store"
)

func TestExportRegeneratesReviewedConceptAndBundleMetadata(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := t.TempDir()
	cfg := config.Config{OKFDir: filepath.Join(root, "okf")}
	st, err := store.Open(filepath.Join(root, "brain.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	now := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	item := model.Item{
		SourceKey: "x:post", SourceType: "x_bookmark", ExternalID: "post",
		CanonicalURL: "https://example.org/post", Title: "Sample", Text: "Primary evidence",
		ContentHash: "v1", PublishedAt: "2006-01-02", UpdatedAt: now, LastSeenAt: now,
	}
	if _, err := st.UpsertItem(ctx, item); err != nil {
		t.Fatal(err)
	}
	export := func(at time.Time, raw bool) {
		t.Helper()
		_, err := Export(ctx, cfg, st, ExportOptions{Now: at, IncludeItems: true, IncludeRaw: raw})
		if err != nil {
			t.Fatal(err)
		}
	}
	export(now, false)
	read := func(rel string) string {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(cfg.OKFDir, rel))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	write := func(rel, value string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(cfg.OKFDir, rel), []byte(value), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(manifestFileName, strings.Replace(read(manifestFileName), `"okf_version": "0.3"`, `"okf_version": "0.2"`, 1))
	write("LICENSE.txt", "Personal collection. Contact the author.")
	write("index.md", "---\nokf_version: \"0.2\"\ntitle: Curated title\ndescription: Custom scope\nlicense: ./LICENSE.txt\nx-team: [alice, bob]\n---\nOld listing\n")
	rel := ItemPath(item)
	// v0.2 recorded the evidence date on its generated item.
	oldGeneration := strings.Replace(read(rel), now.Format(time.RFC3339), item.PublishedAt, 1)
	doc := strings.Replace(oldGeneration, "generated:\n", "verified: {by: 'human:alice', at: '2026-11-21', x-note: inspected}\nx-private: {rank: 3}\ngenerated:\n  x-runner: local\n", 1)
	doc = strings.Replace(doc, "  - resource: ", "  - x-citation: {page: 1}\n    resource: ", 1)
	write(rel, doc)

	export(now.Add(48*time.Hour), false)
	index := read("index.md")
	for _, want := range []string{`okf_version: "0.3"`, "title: Curated title", "description: Custom scope", "license: ./LICENSE.txt", "x-team: [alice, bob]"} {
		if !strings.Contains(index, want) {
			t.Errorf("index missing %q:\n%s", want, index)
		}
	}
	if got := read("LICENSE.txt"); got != "Personal collection. Contact the author." {
		t.Errorf("license changed to %q", got)
	}
	check := func(timestamp string, tier string) {
		t.Helper()
		doc := read(rel)
		for _, want := range []string{"x-note: inspected", "x-runner: local", "x-private: {rank: 3}", "x-citation: {page: 1}"} {
			if !strings.Contains(doc, want) {
				t.Errorf("concept missing %q:\n%s", want, doc)
			}
		}
		fm, _, err := parseMarkdownDocument([]byte(doc))
		if err != nil {
			t.Fatal(err)
		}
		if at := fm["generated"].(map[string]any)["at"]; at != timestamp {
			t.Errorf("generated.at = %v, want %s", at, timestamp)
		}
		if got := trustTier(fm, OKFVersion); got != tier {
			t.Errorf("trust tier = %s, want %s", got, tier)
		}
	}
	check(item.PublishedAt, "human-reviewed")
	change := now.Add(72 * time.Hour)
	export(change, true)
	check(change.Format(time.RFC3339), "unverified")
	export(change.Add(time.Hour), true)
	check(change.Format(time.RFC3339), "unverified")

	write("index.md", "---\nokf_version: [\n---\n")
	if _, err := Export(ctx, cfg, st, ExportOptions{Now: change}); err == nil {
		t.Fatal("export overwrote unreadable bundle metadata")
	}
	if got := read("index.md"); got != "---\nokf_version: [\n---\n" {
		t.Fatal("failed export replaced prior bundle")
	}
}

func TestRegeneratePreservesSourceExtensionsByResource(t *testing.T) {
	t.Parallel()
	doc := Document{
		Path: "entity.md", Type: "Entity", Generated: Generated{By: "dbrain/test", At: "2026-11-24"},
		Sources: []SourceReference{{Resource: "b.md", Title: "New B"}, {Resource: "c.md", Title: "New C"}},
	}
	old := []byte("---\ntype: Entity\nsources:\n  - {resource: a.md, x-source: A}\n  - {resource: b.md, x-source: B}\n---\n")
	rendered, err := regenerateDocument(doc, old)
	if err != nil {
		t.Fatal(err)
	}
	fm, _, err := parseMarkdownDocument([]byte(rendered))
	if err != nil {
		t.Fatal(err)
	}
	sources := fm["sources"].([]any)
	b, c := sources[0].(map[string]any), sources[1].(map[string]any)
	if len(sources) != 2 || b["resource"] != "b.md" || b["x-source"] != "B" || b["title"] != "New B" || c["x-source"] != nil {
		t.Fatalf("source extensions misattributed: %v", sources)
	}
}

func TestMeaningfulMarkdownChanges(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		a, b string
		same bool
	}{
		{"# Heading\n\nParagraph.", "Heading\n=======\n\n\nParagraph.", true},
		{"A plain paragraph.", "A   plain\nparagraph.", true},
		{"[evidence](../sources/a.md#section)", "[evidence](/sources/a.md#section)", true},
		{"[evidence](/sources/a.md)", "[evidence](/sources/b.md)", false},
		{"[evidence](https://example.com/a#1)", "[evidence](https://example.com/a#2)", false},
		{"Text A", "Text B", false},
		{"`a  b`", "`a b`", false},
		{"    if ok:\n        go()", "    if ok:\n    go()", false},
		{"<pre>a  b</pre>", "<pre>a b</pre>", false},
	} {
		if got := sameGeneratedBody("entities/e.md", tc.a, tc.b); got != tc.same {
			t.Errorf("sameGeneratedBody(%q, %q) = %t, want %t", tc.a, tc.b, got, tc.same)
		}
	}
}

func TestRegenerationKeepsAliasedExtensionValues(t *testing.T) {
	t.Parallel()
	previous := []byte(`---
type: Item
title: &original Original title
x-original-title: *original
x-source: &source {resource: a.md, title: A, x-note: retained}
sources: [*source]
---
`)
	doc := Document{
		Path: "item.md", Type: "Item", Title: "New title",
		Sources: []SourceReference{{Resource: "a.md", Title: "New A"}},
	}
	rendered, err := regenerateDocument(doc, previous)
	if err != nil {
		t.Fatal(err)
	}
	meta, _, err := parseMarkdownDocument([]byte(rendered))
	if err != nil {
		t.Fatal(err)
	}
	source := meta["sources"].([]any)[0].(map[string]any)
	if meta["x-original-title"] != "Original title" || source["x-note"] != "retained" || source["title"] != "New A" {
		t.Fatalf("lost or reassigned extension during refresh: %v", meta)
	}
}

func TestRefreshKeepsReviewWithNonFiniteExtension(t *testing.T) {
	t.Parallel()
	previous := []byte("---\ntype: Item\ngenerated: {by: dbrain/test, at: '2026-11-20'}\nverified: {by: 'human:reviewer', at: '2026-11-21'}\nx-score: .nan\n---\nBody\n")
	doc := Document{Path: "item.md", Type: "Item", Generated: Generated{By: "dbrain/test", At: "2026-11-28"}, Body: "Body"}
	rendered, err := regenerateDocument(doc, previous)
	if err != nil {
		t.Fatal(err)
	}
	meta, _, err := parseMarkdownDocument([]byte(rendered))
	if err != nil {
		t.Fatal(err)
	}
	if got := trustTier(meta, OKFVersion); got != "human-reviewed" {
		t.Fatalf("unchanged content lost its review: %s", got)
	}
}

func TestExportRepairsMalformedUTF8OnlyInMarkdownProjection(t *testing.T) {
	t.Parallel()
	title := "Old title \xff"
	raw := "Raw text \xfe after"
	item := model.Item{SourceKey: "x:legacy", ExternalID: "legacy", SourceType: "x_bookmark", Title: title, Text: raw, UserTags: "tag\xff"}
	bundle, err := BuildBundle(store.OKFExportSnapshot{Items: []model.Item{item}}, ExportOptions{IncludeItems: true, IncludeRaw: true})
	if err != nil {
		t.Fatal(err)
	}
	priorDir := t.TempDir()
	itemRel := ItemPath(item)
	prior := filepath.Join(priorDir, itemRel)
	if err := os.MkdirAll(filepath.Dir(prior), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(prior, []byte("---\ntype: Item\nx-curator: legacy\n---\nBody \xfe\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	previous, err := os.OpenRoot(priorDir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = previous.Close() }()
	stage := t.TempDir()
	if err := writeBundle(stage, bundle, previous); err != nil {
		t.Fatal(err)
	}
	for _, d := range bundle.Documents {
		b, err := os.ReadFile(filepath.Join(stage, d.Path))
		if err != nil {
			t.Fatal(err)
		}
		if !utf8.Valid(b) {
			t.Errorf("generated %s contains malformed UTF-8", d.Path)
		}
		if d.Path == itemRel {
			for _, want := range []string{"Old title �", "Raw text � after", "tag�", "x-curator: legacy"} {
				if !strings.Contains(string(b), want) {
					t.Errorf("item missing %q:\n%s", want, b)
				}
			}
		}
	}
	if got, err := ValidateBundle(stage); err != nil || !got.Conformant {
		t.Fatalf("ValidateBundle: %+v, %v", got, err)
	}
}
