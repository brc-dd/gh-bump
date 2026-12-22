package versionfile

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/pelletier/go-toml/v2/unstable"
	"github.com/tailscale/hujson"
	"go.yaml.in/yaml/v4"
)

func locateJSONKey(file string, content []byte, segs []string) ([]Span, error) {
	bom := skipBOM(content)
	doc, err := hujson.Parse(content[bom:])
	if err != nil {
		return nil, fmt.Errorf("%s: invalid JSON: %w", file, err)
	}
	cur := &doc
	for i, seg := range segs {
		obj, ok := cur.Value.(*hujson.Object)
		if !ok {
			if i == 0 {
				return nil, noVersion("%s: key %q not found", file, strings.Join(segs, "."))
			}
			return nil, fmt.Errorf("%s:%d: %q is not an object", file, lineOf(content, bom+cur.StartOffset), strings.Join(segs[:i], "."))
		}
		var next *hujson.Value
		for j := range obj.Members {
			m := &obj.Members[j]
			lit, ok := m.Name.Value.(hujson.Literal)
			if !ok || lit.String() != seg {
				continue
			}
			if next != nil {
				return nil, fmt.Errorf("%s:%d: duplicate key %q", file, lineOf(content, bom+m.Name.StartOffset), strings.Join(segs[:i+1], "."))
			}
			next = &m.Value
		}
		if next == nil {
			return nil, noVersion("%s: key %q not found", file, strings.Join(segs, "."))
		}
		cur = next
	}
	lit, ok := cur.Value.(hujson.Literal)
	if !ok || lit.Kind() != '"' {
		return nil, fmt.Errorf("%s:%d: %q is not a string", file, lineOf(content, bom+cur.StartOffset), strings.Join(segs, "."))
	}
	if bytes.IndexByte(lit, '\\') >= 0 {
		return nil, fmt.Errorf("%s:%d: %q contains escape sequences", file, lineOf(content, bom+cur.StartOffset), strings.Join(segs, "."))
	}
	return []Span{{Start: bom + cur.StartOffset + 1, End: bom + cur.EndOffset - 1}}, nil
}

type tomlHit struct {
	found     bool
	dup       bool
	dupOffset int
	kind      string
	span      Span
	multiline bool
	escaped   bool
	strs      []string
}

func locateTOMLKey(file string, content []byte, segs []string) ([]Span, error) {
	hit, err := lookupTOML(file, content, segs)
	if err != nil {
		return nil, err
	}
	sp, err := tomlStringSpan(file, content, segs, hit)
	if err != nil {
		return nil, err
	}
	return []Span{sp}, nil
}

func lookupTOML(file string, content []byte, target []string) (tomlHit, error) {
	bom := skipBOM(content)
	src := content[bom:]

	var p unstable.Parser
	p.Reset(src)

	var (
		table   []string
		inArray bool
		hit     tomlHit
	)
	for p.NextExpression() {
		expr := p.Expression()
		switch expr.Kind {
		case unstable.Table:
			table = collectTOMLKey(expr.Key())
			inArray = false
			if len(table) >= len(target) && slices.Equal(table[:len(target)], target) {
				hit = tomlHit{found: true, kind: "table", span: rangeToSpan(bom, expr.Raw)}
			}
		case unstable.ArrayTable:
			table = collectTOMLKey(expr.Key())
			inArray = true
			if len(table) >= len(target) && slices.Equal(table[:len(target)], target) {
				hit = tomlHit{found: true, kind: "table", span: rangeToSpan(bom, expr.Raw)}
			}
		case unstable.KeyValue:
			if inArray {
				continue
			}
			full := append(slices.Clone(table), collectTOMLKey(expr.Key())...)
			matchTOMLValue(src, bom, full, expr.Value(), target, &hit)
		}
	}
	if err := p.Error(); err != nil {
		return tomlHit{}, fmt.Errorf("%s: invalid TOML: %w", file, err)
	}
	if hit.dup {
		return tomlHit{}, fmt.Errorf("%s:%d: duplicate key %q", file, lineOf(content, hit.dupOffset), strings.Join(target, "."))
	}
	return hit, nil
}

func collectTOMLKey(it unstable.Iterator) []string {
	var parts []string
	for it.Next() {
		parts = append(parts, string(it.Node().Data))
	}
	return parts
}

func matchTOMLValue(src []byte, bom int, path []string, val *unstable.Node, target []string, hit *tomlHit) {
	if len(path) > len(target) || !slices.Equal(path, target[:len(path)]) {
		return
	}
	if len(path) < len(target) {
		if val.Kind == unstable.InlineTable {
			it := val.Children()
			for it.Next() {
				kv := it.Node()
				if kv.Kind == unstable.KeyValue {
					sub := append(slices.Clone(path), collectTOMLKey(kv.Key())...)
					matchTOMLValue(src, bom, sub, kv.Value(), target, hit)
				}
			}
		}
		return
	}

	if hit.found {
		hit.dup = true
		hit.dupOffset = bom + int(val.Raw.Offset)
		return
	}

	switch val.Kind {
	case unstable.String:
		raw := src[val.Raw.Offset : val.Raw.Offset+val.Raw.Length]
		sp := rangeToSpan(bom, val.Raw)
		switch {
		case bytes.HasPrefix(raw, []byte(`"""`)) || bytes.HasPrefix(raw, []byte(`'''`)):
			*hit = tomlHit{found: true, kind: "string", span: sp, multiline: true}
		case len(raw) >= 2 && raw[0] == '"' && raw[len(raw)-1] == '"':
			inner := raw[1 : len(raw)-1]
			*hit = tomlHit{
				found:   true,
				kind:    "string",
				span:    Span{Start: sp.Start + 1, End: sp.End - 1},
				escaped: bytes.IndexByte(inner, '\\') >= 0,
			}
		case len(raw) >= 2 && raw[0] == '\'' && raw[len(raw)-1] == '\'':
			*hit = tomlHit{
				found: true,
				kind:  "string",
				span:  Span{Start: sp.Start + 1, End: sp.End - 1},
			}
		}
	case unstable.Array:
		var strs []string
		it := val.Children()
		for it.Next() {
			if c := it.Node(); c.Kind == unstable.String {
				strs = append(strs, string(c.Data))
			}
		}
		*hit = tomlHit{found: true, kind: "array", span: rangeToSpan(bom, val.Raw), strs: strs}
	case unstable.InlineTable:
		*hit = tomlHit{found: true, kind: "inline table", span: rangeToSpan(bom, val.Raw)}
	default:
		*hit = tomlHit{found: true, kind: strings.ToLower(val.Kind.String()), span: rangeToSpan(bom, val.Raw)}
	}
}

func rangeToSpan(bom int, r unstable.Range) Span {
	return Span{Start: bom + int(r.Offset), End: bom + int(r.Offset+r.Length)}
}

func tomlStringSpan(file string, content []byte, key []string, hit tomlHit) (Span, error) {
	name := strings.Join(key, ".")
	line := lineOf(content, hit.span.Start)
	switch {
	case !hit.found:
		return Span{}, noVersion("%s: key %q not found", file, name)
	case hit.kind != "string":
		return Span{}, fmt.Errorf("%s:%d: %q is %s, not a string", file, line, name, hit.kind)
	case hit.multiline:
		return Span{}, fmt.Errorf("%s:%d: %q is a multiline string", file, line, name)
	case hit.escaped:
		return Span{}, fmt.Errorf("%s:%d: %q contains escape sequences", file, line, name)
	default:
		return hit.span, nil
	}
}

func locateYAMLKey(file string, content []byte, segs []string) ([]Span, error) {
	dec := yaml.NewDecoder(bytes.NewReader(content))
	var doc yaml.Node
	if err := dec.Decode(&doc); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, noVersion("%s: key %q not found", file, strings.Join(segs, "."))
		}
		return nil, fmt.Errorf("%s: invalid YAML: %w", file, err)
	}
	var extra yaml.Node
	if err := dec.Decode(&extra); err == nil {
		return nil, fmt.Errorf("%s: multiple YAML documents are not supported", file)
	} else if !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("%s: invalid YAML: %w", file, err)
	}
	if len(doc.Content) == 0 {
		return nil, noVersion("%s: key %q not found", file, strings.Join(segs, "."))
	}

	node := doc.Content[0]
	for i, seg := range segs {
		node = dealiasYAML(node)
		if node.Kind != yaml.MappingNode {
			return nil, fmt.Errorf("%s:%d: %q is not a mapping", file, node.Line, strings.Join(segs[:i], "."))
		}
		var next *yaml.Node
		for j := 0; j+1 < len(node.Content); j += 2 {
			k := node.Content[j]
			if k.Kind == yaml.ScalarNode && k.Value == seg {
				if next != nil {
					return nil, fmt.Errorf("%s:%d: duplicate key %q", file, k.Line, strings.Join(segs[:i+1], "."))
				}
				next = node.Content[j+1]
			}
		}
		if next == nil {
			return nil, noVersion("%s: key %q not found", file, strings.Join(segs, "."))
		}
		node = next
	}

	node = dealiasYAML(node)
	name := strings.Join(segs, ".")
	switch {
	case node.Kind != yaml.ScalarNode:
		return nil, fmt.Errorf("%s:%d: %q is not a scalar", file, node.Line, name)
	case node.Style&(yaml.LiteralStyle|yaml.FoldedStyle) != 0:
		return nil, fmt.Errorf("%s:%d: %q is a block scalar", file, node.Line, name)
	case node.ShortTag() == "!!null":
		return nil, fmt.Errorf("%s:%d: %q has no value", file, node.Line, name)
	}

	sp, err := yamlScalarSpan(content, node)
	if err != nil {
		return nil, fmt.Errorf("%s:%d: %q: %w", file, node.Line, name, err)
	}
	return []Span{sp}, nil
}

func dealiasYAML(n *yaml.Node) *yaml.Node {
	for range 64 {
		if n.Kind != yaml.AliasNode || n.Alias == nil {
			break
		}
		n = n.Alias
	}
	return n
}

func yamlScalarSpan(src []byte, n *yaml.Node) (Span, error) {
	pos, ok := lineColOffset(src, n.Line, n.Column)
	if !ok {
		return Span{}, errors.New("could not locate scalar in file")
	}
	// Skip YAML anchor/tag properties (&anchor, !!str) before the scalar text.
	for pos < len(src) && (src[pos] == '&' || src[pos] == '!') {
		for pos < len(src) && src[pos] != ' ' && src[pos] != '\t' && src[pos] != '\n' && src[pos] != '\r' {
			pos++
		}
		for pos < len(src) && (src[pos] == ' ' || src[pos] == '\t') {
			pos++
		}
	}
	lineEnd := pos
	for lineEnd < len(src) && src[lineEnd] != '\n' && src[lineEnd] != '\r' {
		lineEnd++
	}

	switch {
	case n.Style&yaml.DoubleQuotedStyle != 0:
		if pos >= lineEnd || src[pos] != '"' {
			return Span{}, errors.New("expected opening double quote")
		}
		end := pos + 1
		for end < lineEnd && src[end] != '"' {
			if src[end] == '\\' {
				return Span{}, errors.New("quoted value contains escape sequences")
			}
			end++
		}
		if end >= lineEnd || string(src[pos+1:end]) != n.Value {
			return Span{}, errors.New("could not match double-quoted scalar")
		}
		return Span{Start: pos + 1, End: end}, nil

	case n.Style&yaml.SingleQuotedStyle != 0:
		if pos >= lineEnd || src[pos] != '\'' {
			return Span{}, errors.New("expected opening single quote")
		}
		end := pos + 1
		for end < lineEnd && src[end] != '\'' {
			end++
		}
		if end >= lineEnd || string(src[pos+1:end]) != n.Value {
			return Span{}, errors.New("could not match single-quoted scalar")
		}
		return Span{Start: pos + 1, End: end}, nil

	default:
		end := pos + len(n.Value)
		if end > lineEnd || string(src[pos:end]) != n.Value {
			return Span{}, errors.New("could not match plain scalar on single line")
		}
		return Span{Start: pos, End: end}, nil
	}
}

func lineColOffset(src []byte, wantLine, wantCol int) (int, bool) {
	line, col := 1, 1
	for i := 0; i < len(src); {
		if line == wantLine && col == wantCol {
			return i, true
		}
		if src[i] == '\n' {
			line++
			col = 1
			i++
			continue
		}
		// Advance by UTF-8 rune since yaml.Node.Column is rune-based.
		if src[i] < 0x80 {
			i++
		} else {
			_, sz := utf8.DecodeRune(src[i:])
			i += sz
		}
		col++
	}
	return 0, false
}

func locatePattern(file, pattern string, content []byte) ([]Span, error) {
	re, err := regexp.Compile(pattern)
	if err != nil {
		return nil, fmt.Errorf("%s: invalid pattern %q: %w", file, pattern, err)
	}
	group := re.SubexpIndex("version")
	if group < 0 {
		return nil, fmt.Errorf("%s: pattern %q must define named group (?P<version>...)", file, pattern)
	}
	matches := re.FindAllSubmatchIndex(content, -1)
	if len(matches) == 0 {
		return nil, fmt.Errorf("%s: pattern %q matched nothing", file, pattern)
	}
	spans := make([]Span, len(matches))
	for i, m := range matches {
		start, end := m[2*group], m[2*group+1]
		if start < 0 {
			return nil, fmt.Errorf("%s:%d: pattern matched without version group", file, lineOf(content, m[0]))
		}
		spans[i] = Span{Start: start, End: end}
	}
	return spans, nil
}

var (
	annotationMarkerRe = regexp.MustCompile(`x-(?:gh-bump|release-please)-version\b`)
	semverInlineRe     = regexp.MustCompile(`(?:^|[^0-9A-Za-z_])v?(\d+\.\d+\.\d+(?:-[0-9A-Za-z-]+(?:\.[0-9A-Za-z-]+)*)?(?:\+[0-9A-Za-z-]+(?:\.[0-9A-Za-z-]+)*)?)`)
)

func locateAnnotation(file string, content []byte) ([]Span, error) {
	var spans []Span
	offset := 0
	for offset < len(content) {
		end := bytes.IndexByte(content[offset:], '\n')
		if end < 0 {
			end = len(content)
		} else {
			end += offset
		}
		line := content[offset:end]
		if annotationMarkerRe.Match(line) {
			loc := semverInlineRe.FindSubmatchIndex(line)
			if loc == nil {
				return nil, fmt.Errorf("%s:%d: annotation line contains no semantic version", file, lineOf(content, offset))
			}
			spans = append(spans, Span{Start: offset + loc[2], End: offset + loc[3]})
		}
		offset = end + 1
	}
	if len(spans) == 0 {
		return nil, fmt.Errorf("%s: no x-gh-bump-version or x-release-please-version annotations found", file)
	}
	return spans, nil
}

func locatePlainVersion(file string, content []byte) ([]Span, error) {
	start, end := skipBOM(content), len(content)
	for start < end && isASCIISpace(content[start]) {
		start++
	}
	for end > start && isASCIISpace(content[end-1]) {
		end--
	}
	if start == end {
		return nil, fmt.Errorf("%s: file is empty", file)
	}
	if content[start] == 'v' && end-start > 1 && content[start+1] >= '0' && content[start+1] <= '9' {
		start++
	}
	if bytes.ContainsFunc(content[start:end], unicode.IsSpace) {
		return nil, fmt.Errorf("%s: file does not contain a single version token; use pattern or annotation", file)
	}
	return []Span{{Start: start, End: end}}, nil
}

func isASCIISpace(c byte) bool { return c == ' ' || c == '\t' || c == '\n' || c == '\r' }
