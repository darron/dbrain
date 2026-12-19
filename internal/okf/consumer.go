package okf

import (
	"net/url"
	"path"
	"regexp"
	"strings"
	"time"
)

// ConceptSignals describes the trust and lifecycle of the content on disk.
// Verification history and producer extensions remain available in the frontmatter.
type ConceptSignals struct {
	TrustTier       string `json:"trust_tier"`
	Status          string `json:"status"`
	Freshness       string `json:"freshness"`
	SupersededBy    string `json:"superseded_by,omitempty"`
	ReplacementPath string `json:"replacement_path,omitempty"`
}

func conceptSignals(meta map[string]any, version string, now time.Time) ConceptSignals {
	signals := ConceptSignals{
		TrustTier: trustTier(meta, version),
		Status:    "stable",
		Freshness: "unspecified",
	}
	if !okfAbsent(meta["status"]) {
		signals.Status = okfString(meta["status"])
		if signals.Status == "" {
			signals.Status = "malformed"
		}
	}
	if signals.Status == "deprecated" {
		signals.SupersededBy = okfString(meta["superseded_by"])
	}
	if deadline := meta["stale_after"]; !okfAbsent(deadline) {
		at, ok := okfTimestamp(deadline)
		switch {
		case !ok:
			signals.Freshness = "malformed"
		case now.Before(at):
			signals.Freshness = "fresh"
		default:
			signals.Freshness = "stale"
		}
	}
	return signals
}

func trustTier(meta map[string]any, version string) string {
	var cutoff time.Time
	var changed any
	generated, _ := meta["generated"].(map[string]any)
	if !okfAbsent(generated["by"]) {
		// Without a usable change time we cannot establish that a check
		// of a generated document covers this version.
		changed = generated["at"]
		if okfAbsent(changed) {
			return "unverified"
		}
	} else if version == "" || version == "0.1" || version == "0.2" {
		changed = meta["timestamp"]
	}
	if !okfAbsent(changed) {
		var ok bool
		if cutoff, ok = okfTimestamp(changed); !ok {
			return "unverified"
		}
	}
	tier := "unverified"
	for _, entry := range okfList(meta["verified"]) {
		event, _ := entry.(map[string]any)
		actor := okfString(event["by"])
		at, ok := okfTimestamp(event["at"])
		if !ok || (!okfAbsent(changed) && at.Before(cutoff)) || !validActor(actor) {
			continue
		}
		if strings.HasPrefix(actor, "human:") {
			return "human-reviewed"
		}
		tier = "machine-confirmed"
	}
	return tier
}

func okfAbsent(value any) bool {
	switch v := value.(type) {
	case nil:
		return true
	case string:
		return strings.TrimSpace(v) == ""
	case []any:
		return len(v) == 0
	default:
		return false
	}
}

func okfString(value any) string {
	s, _ := value.(string)
	return strings.TrimSpace(s)
}

func okfList(value any) []any {
	if okfAbsent(value) {
		return nil
	}
	if entries, ok := value.([]any); ok {
		return entries
	}
	return []any{value}
}

// time.Parse also accepts one-digit hours, comma fractions and out-of-range
// zone offsets. Check the RFC 3339 syntax before validating the calendar date.
var okfDateTime = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}[Tt][0-9]{2}:[0-9]{2}:[0-9]{2}(\.[0-9]+)?([Zz]|[+-]([01][0-9]|2[0-3]):[0-5][0-9])$`)

func okfTimestamp(value any) (time.Time, bool) {
	switch v := value.(type) {
	case time.Time:
		return v, true
	case string:
		if okfDateTime.MatchString(v) {
			instant, err := time.Parse(time.RFC3339, strings.ToUpper(v))
			return instant, err == nil
		}
		instant, err := time.Parse(time.DateOnly, v)
		return instant, err == nil
	default:
		return time.Time{}, false
	}
}

// An actor ID after the scheme is opaque and can contain whitespace.
var okfActor = regexp.MustCompile(`^([^\s/:]+/\S+|[A-Za-z][A-Za-z0-9+.-]*:(?s:.*\S.*))$`)

func validActor(actor string) bool {
	return okfActor.MatchString(actor)
}

// bundleTargetCandidates resolves a URI reference to paths inside the bundle
// in lookup order. Absolute URIs and paths above the root are external.
func bundleTargetCandidates(from, dest string, legacy bool) ([]string, error) {
	ref, err := url.Parse(strings.TrimSpace(dest))
	if err != nil {
		return nil, err
	}
	if ref.Scheme != "" || ref.Host != "" || ref.Path == "" {
		return nil, nil
	}
	rootRelative := strings.HasPrefix(ref.Path, "/")
	target := path.Join(path.Dir(from), ref.Path)
	if rootRelative {
		target = path.Clean(strings.TrimLeft(ref.Path, "/"))
	}
	if target == ".." || strings.HasPrefix(target, "../") {
		return nil, nil
	}
	targets := []string{target}
	if legacy && !rootRelative {
		fallback := path.Clean(ref.Path)
		if fallback != target && fallback != ".." && !strings.HasPrefix(fallback, "../") {
			targets = append(targets, fallback)
		}
	}
	return targets, nil
}
