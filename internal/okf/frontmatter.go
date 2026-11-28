package okf

import (
	"bytes"
	"fmt"
	"strings"

	"gopkg.in/yaml.v3"
)

// Imported evidence can contain undecodable bytes. OKF Markdown and YAML
// require UTF-8; repair only the projection and retain the source in SQLite.
func projectionText(s string) string {
	return strings.ToValidUTF8(s, "\uFFFD")
}

func RenderDocument(doc Document) (string, error) {
	return regenerateDocument(doc, nil)
}

func regenerateDocument(doc Document, previous []byte) (string, error) {
	if strings.TrimSpace(doc.Path) == "" {
		return "", fmt.Errorf("document path is required")
	}
	if strings.TrimSpace(doc.Type) == "" && doc.Path != "index.md" {
		return "", fmt.Errorf("document %s type is required", doc.Path)
	}
	mapping, err := documentFrontmatter(doc)
	if err != nil {
		return "", err
	}
	body := strings.TrimRight(projectionText(doc.Body), " \t\r\n")
	if body != "" {
		body += "\n"
	}
	if len(previous) > 0 && hasFrontmatter(previous) {
		if err := mergePreviousFrontmatter(doc, mapping, body, previous); err != nil {
			return "", fmt.Errorf("preserve frontmatter in %s: %w", doc.Path, err)
		}
		repairYAMLAliases(mapping, make(map[string]*yaml.Node))
	}
	fm, err := encodeFrontmatter(mapping)
	if err != nil {
		return "", fmt.Errorf("encode frontmatter %s: %w", doc.Path, err)
	}
	return fm + "\n" + body, nil
}

func yamlValue(node *yaml.Node) *yaml.Node {
	if node != nil && node.Kind == yaml.AliasNode {
		return node.Alias
	}
	return node
}

// YAML aliases must follow their anchors. A refresh can replace the original
// anchored field or move it later. Emit its original value at the first use
// in that case, so a preserved extension still denotes the same value.
func repairYAMLAliases(node *yaml.Node, anchors map[string]*yaml.Node) {
	if node.Anchor != "" {
		anchors[node.Anchor] = node
	}
	for i, child := range node.Content {
		if child.Kind == yaml.AliasNode && anchors[child.Value] != child.Alias {
			child = child.Alias
			node.Content[i] = child
		}
		repairYAMLAliases(child, anchors)
	}
}

func documentFrontmatter(doc Document) (*yaml.Node, error) {
	fields := []Field{
		{Name: "type", Value: strings.TrimSpace(doc.Type)},
	}
	if value := strings.TrimSpace(doc.Title); value != "" {
		fields = append(fields, Field{Name: "title", Value: value})
	}
	if value := strings.TrimSpace(doc.Description); value != "" {
		fields = append(fields, Field{Name: "description", Value: value})
	}
	if value := strings.TrimSpace(doc.Resource); value != "" {
		fields = append(fields, Field{Name: "resource", Value: value})
	}
	if len(doc.Tags) > 0 {
		fields = append(fields, Field{Name: "tags", Value: doc.Tags})
	}
	if strings.TrimSpace(doc.Generated.By) != "" {
		fields = append(fields, Field{Name: "generated", Value: doc.Generated})
	}
	if len(doc.Sources) > 0 {
		fields = append(fields, Field{Name: "sources", Value: doc.Sources})
	}
	fields = append(fields, doc.Fields...)

	node := &yaml.Node{Kind: yaml.MappingNode}
	for _, field := range fields {
		name := strings.TrimSpace(field.Name)
		if name == "" || shouldSkipFrontmatterValue(field.Value) {
			continue
		}
		valueNode, err := yamlNodeForValue(field.Value)
		if err != nil {
			return nil, fmt.Errorf("frontmatter %s.%s: %w", doc.Path, name, err)
		}
		node.Content = append(node.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: name}, valueNode)
	}

	return node, nil
}

func encodeFrontmatter(node *yaml.Node) (string, error) {
	var buf bytes.Buffer
	buf.WriteString("---\n")
	encoder := yaml.NewEncoder(&buf)
	encoder.SetIndent(2)
	if err := encoder.Encode(node); err != nil {
		_ = encoder.Close()
		return "", err
	}
	if err := encoder.Close(); err != nil {
		return "", err
	}
	out := strings.TrimSuffix(buf.String(), "...\n")
	out = strings.TrimRight(out, "\n")
	out += "\n---\n"
	return out, nil
}

func yamlNodeForValue(value any) (*yaml.Node, error) {
	switch v := value.(type) {
	case string:
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: strings.TrimSpace(projectionText(v))}, nil
	case bool:
		if v {
			return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!bool", Value: "true"}, nil
		}
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!bool", Value: "false"}, nil
	case int:
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!int", Value: fmt.Sprintf("%d", v)}, nil
	case int64:
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!int", Value: fmt.Sprintf("%d", v)}, nil
	case []string:
		node := &yaml.Node{Kind: yaml.SequenceNode}
		for _, entry := range v {
			entry = strings.TrimSpace(projectionText(entry))
			if entry == "" {
				continue
			}
			node.Content = append(node.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: entry})
		}
		return node, nil
	case Generated:
		node := &yaml.Node{Kind: yaml.MappingNode}
		appendStringMapping(node, "by", v.By)
		appendStringMapping(node, "at", v.At)
		return node, nil
	case []SourceReference:
		node := &yaml.Node{Kind: yaml.SequenceNode}
		for _, source := range v {
			if strings.TrimSpace(source.Resource) == "" {
				continue
			}
			entry := &yaml.Node{Kind: yaml.MappingNode}
			appendStringMapping(entry, "resource", source.Resource)
			appendStringMapping(entry, "title", source.Title)
			node.Content = append(node.Content, entry)
		}
		return node, nil
	default:
		return nil, fmt.Errorf("unsupported value type %T", value)
	}
}

func appendStringMapping(node *yaml.Node, name, value string) {
	value = strings.TrimSpace(projectionText(value))
	if value == "" {
		return
	}
	node.Content = append(node.Content,
		&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: name},
		&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: value},
	)
}

func shouldSkipFrontmatterValue(value any) bool {
	if value == nil {
		return true
	}
	switch v := value.(type) {
	case string:
		return strings.TrimSpace(v) == ""
	case []string:
		for _, entry := range v {
			if strings.TrimSpace(entry) != "" {
				return false
			}
		}
		return true
	default:
		return false
	}
}
