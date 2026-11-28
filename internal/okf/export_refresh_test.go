package okf

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/darron/dbrain/internal/config"
	"github.com/darron/dbrain/internal/model"
	"github.com/darron/dbrain/internal/store"
)

func TestExportRetainsConceptPathAndReviewHistoryAcrossHydration(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	cfg := config.Config{OKFDir: filepath.Join(root, "okf")}
	st, err := store.Open(filepath.Join(root, "brain.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	now := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	opts := ExportOptions{IncludeItems: true, IncludeRaw: true, Now: now}
	item := model.Item{SourceKey: "x:early", SourceType: "x_bookmark", ExternalID: "early", PublishedAt: "2026-01-10", Title: "Hydrated post", ContentHash: "v1", Text: "Some ordinary prose.", UpdatedAt: now, LastSeenAt: now}
	upsert := func() {
		t.Helper()
		if _, err := st.UpsertItem(t.Context(), item); err != nil {
			t.Fatal(err)
		}
	}
	export := func() {
		t.Helper()
		if _, err := Export(t.Context(), cfg, st, opts); err != nil {
			t.Fatal(err)
		}
	}
	upsert()
	export()
	pinned := ItemPath(item)
	full := filepath.Join(cfg.OKFDir, pinned)
	prev, err := os.ReadFile(full)
	if err != nil {
		t.Fatal(err)
	}
	annotated := strings.Replace(string(prev), "generated:\n", "verified: {by: 'human:alice', at: '2026-11-21'}\nx-review-file: ./notes.md\ngenerated:\n", 1)
	annotated = strings.Replace(annotated, validationSkipBegin+"\n## Imported Text\n\nSome ordinary prose.", validationSkipBegin+"\n## Imported Text\n\nSome ordinary\nprose.", 1)
	if !strings.Contains(annotated, "Some ordinary\nprose.") {
		t.Fatal("test did not exercise line wrapping in a marked raw section")
	}
	if err := os.WriteFile(full, []byte(annotated), 0o600); err != nil {
		t.Fatal(err)
	}
	opts.Now = now.Add(48 * time.Hour)
	export()
	current, err := GetBundleConcept(cfg.OKFDir, item.SourceKey)
	if err != nil || current.TrustTier != "human-reviewed" {
		t.Fatalf("rewrapping invalidated the review: tier %q, err %v", current.TrustTier, err)
	}
	item.PublishedAt = "2019-02-11"
	item.ContentHash = "v2"
	upsert()
	export()
	current, err = GetBundleConcept(cfg.OKFDir, item.SourceKey)
	if err != nil {
		t.Fatal(err)
	}
	if current.Path != pinned || current.Frontmatter["x-review-file"] != "./notes.md" || current.Frontmatter["verified"] == nil {
		t.Fatalf("hydrating the same item lost its path or annotations: %+v", current)
	}
	if current.TrustTier != "unverified" || !strings.Contains(current.Body, "2019-02-11") {
		t.Fatalf("updated content or trust incorrect: %+v", current)
	}
	if _, err := os.Stat(filepath.Join(cfg.OKFDir, ItemPath(item))); !os.IsNotExist(err) {
		t.Fatalf("unexpected second path after hydration: %v", err)
	}
	opts.SourceTypes = []string{"youtube"}
	export()
	if _, err := os.Stat(full); !os.IsNotExist(err) {
		t.Fatalf("filtered export retained the excluded concept: %v", err)
	}
}

func TestRegenerationRejectsConflictingConceptOwnership(t *testing.T) {
	t.Parallel()
	item := model.Item{SourceKey: "x:one", SourceType: "x_bookmark"}
	doc := Document{
		Path: ItemPath(item), Type: "Item",
		Fields: []Field{{Name: "dbrain_concept_id", Value: ItemConceptID(item)}},
	}
	old := []byte("---\ntype: Item\ndbrain_concept_id: item/other\nverified: {by: 'human:alice', at: '2026-11-21'}\n---\n")
	if _, err := regenerateDocument(doc, old); err == nil {
		t.Fatal("regenerated a path declared by another concept")
	}
	previous := map[string]string{"item/other": doc.Path}
	_, err := buildBundle(store.OKFExportSnapshot{Items: []model.Item{item}}, ExportOptions{IncludeItems: true}, previous)
	if err == nil {
		t.Fatal("reassigned an existing manifest path to another concept")
	}
}

func TestPriorManifestRejectsAmbiguousOrUnsafeConceptPaths(t *testing.T) {
	t.Parallel()
	for _, entries := range []string{
		`{"path":"../outside.md","dbrain_concept_id":"item/one"}`,
		`{"path":"items/index.md","dbrain_concept_id":"item/one"}`,
		`{"path":"bundle.md","dbrain_concept_id":"item/one"}`,
		`{"path":"one.md","dbrain_concept_id":"item/one"},{"path":"two.md","dbrain_concept_id":"item/one"}`,
		`{"path":"one.md","dbrain_concept_id":"item/one"},{"path":"ONE.md","dbrain_concept_id":"item/two"}`,
	} {
		dir := t.TempDir()
		payload := `{"okf_version":"0.3","profile":"private","concepts":[` + entries + `]}`
		if err := os.WriteFile(filepath.Join(dir, manifestFileName), []byte(payload), 0o600); err != nil {
			t.Fatal(err)
		}
		root, err := os.OpenRoot(dir)
		if err != nil {
			t.Fatal(err)
		}
		_, err = previousConceptPaths(root)
		_ = root.Close()
		if err == nil {
			t.Errorf("accepted manifest entries %s", entries)
		}
	}
}
