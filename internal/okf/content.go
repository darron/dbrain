package okf

import (
	"bytes"
	"net/url"
	"path"
	"regexp"
	"strings"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/renderer/html"
	"github.com/yuin/goldmark/text"
)

var (
	// Used only for an in-memory comparison. Preserve raw HTML and all URI
	// schemes so a change that would be hidden by an HTML sanitizer is visible.
	contentMarkdown = goldmark.New(goldmark.WithExtensions(extension.Table, extension.Footnote), goldmark.WithRendererOptions(html.WithUnsafe()))
	proseWhitespace = regexp.MustCompile(`[ \t]+`)
)

func sameGeneratedBody(from, a, b string) bool {
	a = strings.Trim(strings.ReplaceAll(a, "\r\n", "\n"), "\n")
	b = strings.Trim(strings.ReplaceAll(b, "\r\n", "\n"), "\n")
	if a == b {
		return true
	}
	return comparableMarkdown(from, a) == comparableMarkdown(from, b)
}

func comparableMarkdown(from, body string) string {
	source := []byte(body)
	doc := contentMarkdown.Parser().Parse(text.NewReader(source))
	var prose []*ast.Text
	var rawHTML bool
	_ = ast.Walk(doc, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		if entering {
			switch n := node.(type) {
			case *ast.Link:
				n.Destination = canonicalLink(from, n.Destination)
			case *ast.Image:
				n.Destination = canonicalLink(from, n.Destination)
			case *ast.CodeSpan:
				return ast.WalkSkipChildren, nil
			case *ast.HTMLBlock:
				// CommonMark type 2 is an HTML comment. The exporter uses
				// these around evidence sections; they cannot style prose.
				if n.HTMLBlockType != ast.HTMLBlockType2 {
					rawHTML = true
				}
			case *ast.RawHTML:
				first := n.Segments.At(0)
				if !bytes.HasPrefix(first.Value(source), []byte("<!--")) {
					rawHTML = true
				}
			case *ast.Text:
				prose = append(prose, n)
			}
		}
		return ast.WalkContinue, nil
	})
	// HTML can give whitespace significance. When present, let the Markdown
	// renderer preserve it. Literal code is always kept byte-for-byte.
	if !rawHTML {
		for _, n := range prose {
			value := n.Value(source)
			normalized := proseWhitespace.ReplaceAll(value, []byte(" "))
			if n.SoftLineBreak() {
				normalized = append(normalized, ' ')
				n.SetSoftLineBreak(false)
			}
			if !bytes.Equal(value, normalized) {
				n.Segment = text.NewSegment(len(source), len(source)+len(normalized))
				source = append(source, normalized...)
			}
		}
	}
	var buf bytes.Buffer
	if err := contentMarkdown.Renderer().Render(&buf, source, doc); err != nil {
		return body
	}
	return buf.String()
}

// Normalize local references to the same target without changing external
// URIs, encoded separators, query strings, or fragments.
func canonicalLink(from string, dest []byte) []byte {
	ref, err := url.Parse(string(dest))
	if err != nil || ref.Scheme != "" || ref.Host != "" || ref.Path == "" {
		return dest
	}
	escaped := ref.EscapedPath()
	target := path.Clean(strings.TrimPrefix(escaped, "/"))
	if !strings.HasPrefix(escaped, "/") {
		target = path.Join(path.Dir(from), escaped)
	}
	if target == ".." || strings.HasPrefix(target, "../") {
		return dest
	}
	ref.RawPath = "/" + target
	ref.Path, err = url.PathUnescape(ref.RawPath)
	if err != nil {
		return dest
	}
	return []byte(ref.String())
}
