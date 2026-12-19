package mcpserver

func okfSearchOutputSchema() map[string]interface{} {
	return objectSchema(map[string]interface{}{
		"bundle":  scalarSchema("string", "Configured OKF bundle directory searched."),
		"query":   scalarSchema("string", "Search query used."),
		"count":   scalarSchema("integer", "Number of OKF concepts returned."),
		"results": arraySchema(okfSearchResultSchema()),
	}, "bundle", "count", "results")
}

func okfGetOutputSchema() map[string]interface{} {
	return objectSchema(map[string]interface{}{
		"bundle":             scalarSchema("string", "Configured OKF bundle directory read."),
		"include_markdown":   scalarSchema("boolean", "Whether markdown was included in the response."),
		"max_chars":          scalarSchema("integer", "Maximum body/markdown characters requested after caps."),
		"body_truncated":     scalarSchema("boolean", "Whether concept body was truncated."),
		"markdown_truncated": scalarSchema("boolean", "Whether concept markdown was truncated."),
		"concept":            okfConceptSchema(),
	}, "bundle", "concept")
}

func okfConceptProperties() map[string]interface{} {
	return map[string]interface{}{
		"path":               scalarSchema("string", "Relative OKF concept path."),
		"type":               scalarSchema("string", "OKF concept type."),
		"title":              scalarSchema("string", "Concept title."),
		"description":        scalarSchema("string", "Concept description."),
		"dbrain_concept_id":  scalarSchema("string", "Stable dbrain producer extension id."),
		"dbrain_source_key":  scalarSchema("string", "Underlying dbrain source key when applicable."),
		"dbrain_source_type": scalarSchema("string", "Underlying dbrain source type or derived kind."),
		"trust_tier":         scalarSchema("string", "Highest current verification tier: unverified, machine-confirmed, or human-reviewed."),
		"status":             scalarSchema("string", "Declared lifecycle status. Defaults to stable."),
		"freshness":          scalarSchema("string", "Fresh, stale, unspecified, or malformed according to stale_after (lowercase)."),
		"replacement_path":   scalarSchema("string", "Resolved, readable replacement concept path for dbrain_okf_get."),
		"superseded_by":      scalarSchema("string", "Replacement reference as written in a deprecated concept."),
	}
}

func okfSearchResultSchema() map[string]interface{} {
	properties := okfConceptProperties()
	properties["snippet"] = scalarSchema("string", "Search snippet from the concept document.")
	return objectSchema(properties, "path", "type", "title", "dbrain_concept_id", "trust_tier", "status", "freshness")
}

func okfConceptSchema() map[string]interface{} {
	properties := okfConceptProperties()
	properties["frontmatter"] = genericObjectSchema("Parsed OKF YAML frontmatter. Values without a JSON equivalent are returned as YAML text.")
	properties["body"] = scalarSchema("string", "Markdown body without frontmatter, possibly truncated.")
	properties["markdown"] = scalarSchema("string", "Full rendered Markdown when requested, possibly truncated.")
	return objectSchema(properties, "path", "type", "title", "dbrain_concept_id", "trust_tier", "status", "freshness", "frontmatter", "body")
}
