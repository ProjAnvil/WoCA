// x-mcp-header tool parameters (specification 2026-07-28, SEP-2243): a
// server may annotate primitive, properties-reachable parameters so the
// client mirrors their values into Mcp-Param-{name} headers on every
// tools/call POST. Annotations that violate the constraints invalidate the
// whole tool definition; over HTTP such tools are excluded from tools/list.

package mcp

import (
	"encoding/base64"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// paramHeader is one x-mcp-header annotation: the property path of the
// annotated parameter and the header name suffix it mirrors into.
type paramHeader struct {
	path   []string
	header string
}

// validateParamHeaders extracts the annotations from an inputSchema and
// reports whether the schema is valid: every annotation must sit on a
// property statically reachable from the schema root through a chain of
// properties keys only, carry a header-suffix token, name a primitive type
// (string, integer, or boolean), and be case-insensitively unique.
func validateParamHeaders(schema map[string]any) ([]paramHeader, bool) {
	var out []paramHeader
	seen := map[string]bool{}
	ok := walkParamHeaders(schema, nil, true, &out, seen)
	return out, ok
}

// walkParamHeaders recurses over one schema node. reachable marks positions
// whose properties chain back to the schema root; anything found through
// items, composition, or conditional keywords is not reachable, and an
// annotation there invalidates the tool.
func walkParamHeaders(node map[string]any, path []string, reachable bool, out *[]paramHeader, seen map[string]bool) bool {
	if hdr, ok := node["x-mcp-header"]; ok {
		if !reachable {
			return false
		}
		name, ok := hdr.(string)
		if !ok || !isToken(name) || name == "" {
			return false
		}
		switch node["type"] {
		case "string", "integer", "boolean":
		default:
			return false // non-primitive or untyped: annotation invalid
		}
		lower := strings.ToLower(name)
		if seen[lower] {
			return false // case-insensitive duplicates are invalid
		}
		seen[lower] = true
		*out = append(*out, paramHeader{path: slices.Clone(path), header: name})
	}
	for key, child := range node {
		if key == "properties" {
			// The properties chain extends reachability for the child schemas.
			props, ok := child.(map[string]any)
			if !ok {
				continue
			}
			for propName, prop := range props {
				propMap, ok := prop.(map[string]any)
				if !ok {
					continue
				}
				p := append(slices.Clone(path), propName)
				if !walkParamHeaders(propMap, p, reachable, out, seen) {
					return false
				}
			}
			continue
		}
		// Descending through any other keyword (items, oneOf, if/then, ...)
		// leaves the reachable chain. Composition keywords hold arrays of
		// schemas; their elements must be inspected so a misplaced
		// annotation is still caught.
		for _, elem := range schemaChildren(child) {
			if !walkParamHeaders(elem, path, false, out, seen) {
				return false
			}
		}
	}
	return true
}

// schemaChildren extracts the map-shaped sub-schemas of a keyword's value:
// the value itself when it is an object, each element when it is an array.
func schemaChildren(v any) []map[string]any {
	switch t := v.(type) {
	case map[string]any:
		return []map[string]any{t}
	case []any:
		var out []map[string]any
		for _, e := range t {
			if m, ok := e.(map[string]any); ok {
				out = append(out, m)
			}
		}
		return out
	}
	return nil
}

// isToken reports whether s is an RFC 9110 field-name token.
func isToken(s string) bool {
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case strings.ContainsRune("!#$%&'*+-.^_`|~", r):
		default:
			return false
		}
	}
	return s != ""
}

// paramHeaderValues extracts the header values for a call's arguments: the
// instance value at each annotated property's exact path, formatted per the
// specification (string as-is, integer decimal, boolean lowercase) and
// encoded for safe header transmission. Absent or null values omit the
// header. The returned map's keys are the full header names
// ("Mcp-Param-{name}").
func paramHeaderValues(specs []paramHeader, args map[string]any) map[string]string {
	if len(specs) == 0 || args == nil {
		return nil
	}
	var out map[string]string
	for _, spec := range specs {
		v, ok := valueAtPath(args, spec.path)
		if !ok || v == nil {
			continue
		}
		var s string
		switch val := v.(type) {
		case string:
			s = val
		case bool:
			s = strconv.FormatBool(val)
		case float64:
			s = strconv.FormatFloat(val, 'f', -1, 64)
		case int:
			s = strconv.Itoa(val)
		case int64:
			s = strconv.FormatInt(val, 10)
		default:
			continue
		}
		if out == nil {
			out = map[string]string{}
		}
		out["Mcp-Param-"+spec.header] = encodeHeaderValue(s)
	}
	return out
}

// valueAtPath reads the value at a property path (properties keys only).
func valueAtPath(args map[string]any, path []string) (any, bool) {
	var cur any = args
	for _, key := range path {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil, false
		}
		cur, ok = m[key]
		if !ok {
			return nil, false
		}
	}
	return cur, true
}

// encodeHeaderValue renders s as an HTTP header value: plain when it is
// visible ASCII (plus interior space and tab, per RFC 9110 field values),
// otherwise Base64 of its UTF-8 bytes in the specification's sentinel
// format. Values that merely look like the sentinel are also encoded.
func encodeHeaderValue(s string) string {
	if headerPlainSafe(s) && !strings.HasPrefix(s, "=?base64?") {
		return s
	}
	return "=?base64?" + base64.StdEncoding.EncodeToString([]byte(s)) + "?="
}

// headerPlainSafe reports whether s can travel as a plain header value:
// non-empty, no leading or trailing whitespace, and every rune a visible
// ASCII character, space, or tab.
func headerPlainSafe(s string) bool {
	if s == "" {
		return false
	}
	for i, r := range s {
		switch {
		case r >= 0x21 && r <= 0x7E:
		case (r == ' ' || r == '\t') && i > 0:
		default:
			return false
		}
	}
	return true
}

// String implements fmt.Stringer for diagnostics.
func (p paramHeader) String() string {
	return fmt.Sprintf("%s=%s", strings.Join(p.path, "."), p.header)
}
