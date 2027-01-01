package workflow

import (
	"fmt"
)

// Eval evaluates one predicate against a node result. A missing path is
// nil: exists/empty answer that, every other op is false against it.
func Eval(p Predicate, result any) bool {
	v := pathValue(result, p.Path)
	switch p.Op {
	case "exists":
		return v != nil
	case "empty":
		switch t := v.(type) {
		case nil:
			return true
		case []any:
			return len(t) == 0
		case string:
			return t == ""
		}
		return false
	case "eq":
		return equalJSON(v, p.Value)
	case "ne":
		return !equalJSON(v, p.Value)
	case "in":
		list, ok := p.Value.([]any)
		if !ok {
			return false
		}
		for _, item := range list {
			if equalJSON(v, item) {
				return true
			}
		}
		return false
	case "gte", "lte":
		a, aok := numberOf(v)
		b, bok := numberOf(p.Value)
		if !aok || !bok {
			return false
		}
		if p.Op == "gte" {
			return a >= b
		}
		return a <= b
	}
	return false
}

// pathValue walks a dotted path into decoded JSON data.
func pathValue(v any, path string) any {
	if path == "" {
		return v
	}
	seg, rest := path, ""
	for i := 0; i < len(path); i++ {
		if path[i] == '.' {
			seg, rest = path[:i], path[i+1:]
			break
		}
	}
	m, ok := v.(map[string]any)
	if !ok {
		return nil
	}
	next, ok := m[seg]
	if !ok {
		return nil
	}
	if rest == "" {
		return next
	}
	return pathValue(next, rest)
}

// equalJSON compares decoded JSON values across Go's numeric
// representations (float64 vs int).
func equalJSON(a, b any) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	if an, ok := numberOf(a); ok {
		if bn, ok2 := numberOf(b); ok2 {
			return an == bn
		}
		return false
	}
	switch at := a.(type) {
	case string:
		bs, ok := b.(string)
		return ok && at == bs
	case bool:
		bb, ok := b.(bool)
		return ok && at == bb
	}
	return fmt.Sprint(a) == fmt.Sprint(b)
}

// numberOf converts any JSON number flavor to float64.
func numberOf(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	}
	return 0, false
}

// render templates {{node}}, {{node.field}}, and {{item}} /
// {{item.field}} references into text. Unknown references render empty.
func render(text string, results map[string]any, item any) string {
	out := text
	// {{item...}} first (longest match wins over {{...}} generally).
	out = replaceRefs(out, "item", item)
	for name, res := range results {
		out = replaceRefs(out, name, res)
	}
	return out
}

// replaceRefs substitutes {{name}} and {{name.path...}} in text.
func replaceRefs(text, name string, value any) string {
	out := text
	// Loop replaces until stable: at most len refinements.
	for i := 0; i < 8; i++ {
		replaced := substituteOne(out, name, value)
		if replaced == out {
			break
		}
		out = replaced
	}
	return out
}

// substituteOne replaces the first {{name...}} reference in text.
func substituteOne(text, name string, value any) string {
	for i := 0; i+len(name)+4 <= len(text); i++ {
		if text[i] != '{' || text[i+1] != '{' {
			continue
		}
		rest := text[i+2:]
		if len(rest) < len(name) || rest[:len(name)] != name {
			continue
		}
		tail := rest[len(name):]
		end := -1
		for j := 0; j < len(tail); j++ {
			if tail[j] == '}' {
				end = j
				break
			}
		}
		if end < 0 {
			continue
		}
		path := tail[:end]
		if path != "" && path[0] != '.' {
			continue // a longer name sharing the prefix
		}
		var v any = value
		if path != "" {
			v = pathValue(value, path[1:])
		}
		// The reference consumes "{{", name, path, and "}}".
		return text[:i] + stringify(v) + text[i+2+len(name)+end+2:]
	}
	return text
}

// stringify renders a referenced value into template text.
func stringify(v any) string {
	switch t := v.(type) {
	case nil:
		return ""
	case string:
		return t
	case bool:
		if t {
			return "true"
		}
		return "false"
	default:
		return fmt.Sprint(t)
	}
}
