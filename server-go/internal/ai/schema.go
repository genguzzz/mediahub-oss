package ai

// Tool input schemas: the JSON Schema the model sees (tools/list) is also what a call is checked against before the
// tool runs (the Node server's zod schemas), so a bad id or path never reaches a route. Only the keywords the tools
// use are supported: type, enum, pattern, minLength / maxLength (JavaScript string length), minimum / maximum,
// minItems / maxItems, items, properties, required. Unknown keys are ignored.

import (
	"fmt"
	"math"
	"regexp"
	"sync"
)

// P is a JSON Schema object.
type P = map[string]any

func obj_(props P, required ...string) P {
	s := P{"type": "object", "properties": props}
	if len(required) > 0 {
		s["required"] = required
	}
	return s
}

// with is a copy of p with k set.
func with(p P, k string, v any) P {
	out := P{}
	for x, y := range p {
		out[x] = y
	}
	out[k] = v
	return out
}

var patterns sync.Map // pattern → *regexp.Regexp

func pattern(s string) *regexp.Regexp {
	if r, ok := patterns.Load(s); ok {
		return r.(*regexp.Regexp)
	}
	r := regexp.MustCompile(s)
	patterns.Store(s, r)
	return r
}

func asFloat(v any) (float64, bool) {
	switch x := v.(type) {
	case int:
		return float64(x), true
	case float64:
		return x, true
	}
	return 0, false
}

// validate returns what is wrong with v ("items.0.title 必填"); nil when it fits.
func validate(s P, v any, path string) []string {
	at := path
	if at == "" {
		at = "参数"
	}
	bad := func(msg string) []string { return []string{at + " " + msg} }
	switch s["type"] {
	case "object":
		m, ok := v.(map[string]any)
		if !ok {
			return bad("应为对象")
		}
		var out []string
		if req, ok := s["required"].([]string); ok {
			for _, k := range req {
				if m[k] == nil {
					out = append(out, join2(path, k)+" 必填")
				}
			}
		}
		props, _ := s["properties"].(P)
		for k, ps := range props {
			if x, ok := m[k]; ok && x != nil {
				out = append(out, validate(ps.(P), x, join2(path, k))...)
			}
		}
		return out
	case "array":
		l, ok := v.([]any)
		if !ok {
			return bad("应为数组")
		}
		if n, ok := asFloat(s["minItems"]); ok && float64(len(l)) < n {
			return bad(fmt.Sprintf("至少 %v 项", n))
		}
		if n, ok := asFloat(s["maxItems"]); ok && float64(len(l)) > n {
			return bad(fmt.Sprintf("最多 %v 项", n))
		}
		var out []string
		if is, ok := s["items"].(P); ok {
			for i, x := range l {
				out = append(out, validate(is, x, join2(path, fmt.Sprint(i)))...)
			}
		}
		return out
	case "string":
		x, ok := v.(string)
		if !ok {
			return bad("应为字符串")
		}
		if n, ok := asFloat(s["minLength"]); ok && float64(utf16Len(x)) < n {
			return bad(fmt.Sprintf("至少 %v 个字", n))
		}
		if n, ok := asFloat(s["maxLength"]); ok && float64(utf16Len(x)) > n {
			return bad(fmt.Sprintf("最多 %v 个字", n))
		}
		if p, ok := s["pattern"].(string); ok && !pattern(p).MatchString(x) {
			return bad("格式不对")
		}
		if e, ok := s["enum"].([]string); ok {
			for _, y := range e {
				if x == y {
					return nil
				}
			}
			return bad(fmt.Sprintf("只能是 %v", e))
		}
		return nil
	case "integer", "number":
		x, ok := v.(float64)
		if !ok {
			return bad("应为数字")
		}
		if s["type"] == "integer" && x != math.Trunc(x) {
			return bad("应为整数")
		}
		if n, ok := asFloat(s["minimum"]); ok && x < n {
			return bad(fmt.Sprintf("不能小于 %v", n))
		}
		if n, ok := asFloat(s["maximum"]); ok && x > n {
			return bad(fmt.Sprintf("不能大于 %v", n))
		}
		return nil
	case "boolean":
		if _, ok := v.(bool); !ok {
			return bad("应为 true / false")
		}
	}
	return nil
}

func join2(path, k string) string {
	if path == "" {
		return k
	}
	return path + "." + k
}
