package server_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/CodeWithMa/flac-hash/internal/server"
)

func loadOpenAPI(t *testing.T) map[string]any {
	t.Helper()
	src, err := os.ReadFile("../../api/openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	doc, err := parseYAML(string(src))
	if err != nil {
		t.Fatalf("api/openapi.yaml: %v", err)
	}
	return doc.(map[string]any)
}

func TestOpenAPIDescribesEveryRoute(t *testing.T) {
	t.Parallel()
	doc := loadOpenAPI(t)
	if doc["openapi"] != "3.1.0" {
		t.Errorf("openapi %v, want 3.1.0", doc["openapi"])
	}
	var documented []string
	for path, item := range doc["paths"].(map[string]any) {
		for method := range item.(map[string]any) {
			documented = append(documented, strings.ToUpper(method)+" "+path)
		}
	}
	registered := server.Routes()
	sort.Strings(documented)
	sort.Strings(registered)
	if !slices.Equal(documented, registered) {
		t.Errorf("documented routes %v, registered %v", documented, registered)
	}

	desc := doc["info"].(map[string]any)["description"].(string)
	for _, n := range []int{server.MaxLookupBody, server.MaxSubmissionBody} {
		if !strings.Contains(desc, thousands(n)+" bytes") {
			t.Errorf("the description does not give the body cap %d", n)
		}
	}
}

// thousands writes n with commas between groups of three digits.
func thousands(n int) string {
	s := strconv.Itoa(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

type example struct {
	name   string
	input  any // request body, or path parameter value
	status int
	output any
}

// operationExamples pairs each request example with the one response
// example of the same name. Response examples without a request are allowed
// only for statuses a request body alone cannot cause.
func operationExamples(t *testing.T, op map[string]any) []example {
	t.Helper()
	inputs := map[string]any{}
	if body, ok := op["requestBody"].(map[string]any); ok {
		for name, ex := range dig(body, "content", "application/json", "examples") {
			inputs[name] = ex.(map[string]any)["value"]
		}
	}
	if params, ok := op["parameters"].([]any); ok {
		for _, p := range params {
			for name, ex := range dig(p.(map[string]any), "examples") {
				inputs[name] = ex.(map[string]any)["value"]
			}
		}
	}
	if len(inputs) == 0 {
		inputs["ok"] = nil
	}
	outputs := map[string]example{}
	for code, resp := range op["responses"].(map[string]any) {
		status, err := strconv.Atoi(code)
		if err != nil {
			t.Fatalf("response %q is not a status", code)
		}
		for name, ex := range dig(resp.(map[string]any), "content", "application/json", "examples") {
			if _, dup := outputs[name]; dup {
				t.Errorf("response example %q appears twice", name)
			}
			outputs[name] = example{name: name, status: status, output: ex.(map[string]any)["value"]}
		}
	}
	var out []example
	for name, in := range inputs {
		ex, ok := outputs[name]
		if !ok {
			t.Errorf("request example %q has no response example", name)
			continue
		}
		ex.input = in
		out = append(out, ex)
		delete(outputs, name)
	}
	for name, ex := range outputs {
		switch ex.status {
		case http.StatusUnauthorized, http.StatusServiceUnavailable:
		default:
			t.Errorf("response example %q (%d) has no request example", name, ex.status)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].name < out[j].name })
	return out
}

func dig(m map[string]any, keys ...string) map[string]any {
	for _, k := range keys {
		next, ok := m[k].(map[string]any)
		if !ok {
			return nil
		}
		m = next
	}
	return m
}

var dateValue = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)

// normalizeDates replaces first and last seen dates, which depend on the day
// the test runs, with a placeholder.
func normalizeDates(v any) any {
	switch v := v.(type) {
	case map[string]any:
		for k, x := range v {
			if s, ok := x.(string); ok && (k == "first_seen" || k == "last_seen") && dateValue.MatchString(s) {
				v[k] = "DATE"
			} else {
				v[k] = normalizeDates(x)
			}
		}
	case []any:
		for i, x := range v {
			v[i] = normalizeDates(x)
		}
	}
	return v
}

// TestOpenAPIExamplesAreWhatTheServerSays sends every documented example
// request to the real handler, submissions first, and expects the
// documented response.
func TestOpenAPIExamplesAreWhatTheServerSays(t *testing.T) {
	t.Parallel()
	doc := loadOpenAPI(t)
	h := newHarness(t)
	key := h.key("example")
	paths := doc["paths"].(map[string]any)
	order := []string{"POST /v1/submissions", "POST /v1/lookup", "GET /v1/audio/{md5}", "GET /healthz"}
	for _, route := range order {
		method, path, _ := strings.Cut(route, " ")
		op := dig(paths, path, strings.ToLower(method))
		if op == nil {
			t.Fatalf("%s is not documented", route)
		}
		for _, ex := range operationExamples(t, op) {
			t.Run(route+" "+ex.name, func(t *testing.T) {
				url, body := path, ""
				if strings.Contains(path, "{") {
					url = regexp.MustCompile(`\{[^}]+\}`).ReplaceAllString(path, fmt.Sprint(ex.input))
				} else if ex.input != nil {
					b, err := json.Marshal(ex.input)
					if err != nil {
						t.Fatal(err)
					}
					body = string(b)
				}
				w := h.do(method, url, body, "Authorization", "Bearer "+key)
				if w.Code != ex.status {
					t.Fatalf("status %d, documented %d; body %s", w.Code, ex.status, w.Body)
				}
				var got any
				if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
					t.Fatal(err)
				}
				if !reflect.DeepEqual(normalizeDates(got), normalizeDates(ex.output)) {
					want, _ := json.Marshal(ex.output)
					t.Fatalf("body\n%s\ndocumented\n%s", w.Body, want)
				}
			})
		}
	}
}

// parseYAML reads the subset of YAML that api/openapi.yaml keeps to: block
// mappings and sequences indented with spaces, plain and quoted scalars,
// literal block scalars, and JSON flow values on one line. It returns an
// error for anything else rather than guess.
func parseYAML(src string) (any, error) {
	var lines []yamlLine
	for i, raw := range strings.Split(src, "\n") {
		trimmed := strings.TrimLeft(raw, " ")
		if strings.Contains(raw, "\t") {
			return nil, fmt.Errorf("line %d: tab", i+1)
		}
		lines = append(lines, yamlLine{i + 1, len(raw) - len(trimmed), strings.TrimRight(trimmed, " ")})
	}
	p := &yamlParser{lines: lines}
	p.skipBlank()
	v, err := p.block(0)
	if err != nil {
		return nil, err
	}
	p.skipBlank()
	if p.i < len(p.lines) {
		return nil, fmt.Errorf("line %d: unexpected indentation", p.lines[p.i].n)
	}
	return v, nil
}

type yamlLine struct {
	n      int
	indent int
	text   string
}

type yamlParser struct {
	lines []yamlLine
	i     int
}

func (p *yamlParser) skipBlank() {
	for p.i < len(p.lines) && (p.lines[p.i].text == "" || strings.HasPrefix(p.lines[p.i].text, "#")) {
		p.i++
	}
}

// block parses the mapping or sequence whose entries start at indent.
func (p *yamlParser) block(indent int) (any, error) {
	if p.i >= len(p.lines) || p.lines[p.i].indent != indent {
		return nil, fmt.Errorf("line %d: expected a block at indent %d", p.lines[min(p.i, len(p.lines)-1)].n, indent)
	}
	if strings.HasPrefix(p.lines[p.i].text+" ", "- ") {
		return p.sequence(indent)
	}
	return p.mapping(indent)
}

func (p *yamlParser) sequence(indent int) (any, error) {
	out := []any{}
	for p.skipBlank(); p.i < len(p.lines) && p.lines[p.i].indent == indent && strings.HasPrefix(p.lines[p.i].text, "- "); p.skipBlank() {
		l := &p.lines[p.i]
		rest := l.text[2:]
		if _, _, isKey := splitKey(rest); isKey {
			// "- key: value" starts a mapping indented past the dash.
			l.indent, l.text = indent+2, rest
			v, err := p.mapping(indent + 2)
			if err != nil {
				return nil, err
			}
			out = append(out, v)
			continue
		}
		v, err := scalar(rest, l.n)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
		p.i++
	}
	return out, nil
}

func (p *yamlParser) mapping(indent int) (any, error) {
	out := map[string]any{}
	for p.skipBlank(); p.i < len(p.lines) && p.lines[p.i].indent == indent; p.skipBlank() {
		l := p.lines[p.i]
		key, rest, ok := splitKey(l.text)
		if !ok {
			return nil, fmt.Errorf("line %d: expected key: value", l.n)
		}
		if _, dup := out[key]; dup {
			return nil, fmt.Errorf("line %d: duplicate key %q", l.n, key)
		}
		p.i++
		switch rest {
		case "":
			p.skipBlank()
			if p.i >= len(p.lines) || p.lines[p.i].indent <= indent {
				return nil, fmt.Errorf("line %d: %q has no value", l.n, key)
			}
			v, err := p.block(p.lines[p.i].indent)
			if err != nil {
				return nil, err
			}
			out[key] = v
		case "|":
			var text []string
			for p.i < len(p.lines) && (p.lines[p.i].text == "" || p.lines[p.i].indent > indent) {
				text = append(text, p.lines[p.i].text)
				p.i++
			}
			out[key] = strings.TrimRight(strings.Join(text, "\n"), "\n") + "\n"
		default:
			v, err := scalar(rest, l.n)
			if err != nil {
				return nil, err
			}
			out[key] = v
		}
	}
	return out, nil
}

// splitKey splits "key: value" or "key:" with a plain or single-quoted key.
func splitKey(s string) (key, rest string, ok bool) {
	if strings.HasPrefix(s, "'") {
		end := strings.Index(s[1:], "'")
		if end < 0 || !strings.HasPrefix(s[end+2:], ":") {
			return "", "", false
		}
		return s[1 : end+1], strings.TrimSpace(s[end+3:]), true
	}
	if strings.HasPrefix(s, "{") || strings.HasPrefix(s, "[") || strings.HasPrefix(s, `"`) {
		return "", "", false
	}
	if k, r, found := strings.Cut(s, ": "); found {
		return k, strings.TrimSpace(r), true
	}
	if k, found := strings.CutSuffix(s, ":"); found {
		return k, "", true
	}
	return "", "", false
}

var yamlNumber = regexp.MustCompile(`^-?[0-9]+(\.[0-9]+)?$`)

func scalar(s string, line int) (any, error) {
	switch {
	case strings.HasPrefix(s, "{"), strings.HasPrefix(s, "["), strings.HasPrefix(s, `"`):
		var v any
		if err := json.Unmarshal([]byte(s), &v); err != nil {
			return nil, fmt.Errorf("line %d: flow value is not JSON: %w", line, err)
		}
		return v, nil
	case strings.HasPrefix(s, "'"):
		if len(s) < 2 || !strings.HasSuffix(s, "'") {
			return nil, fmt.Errorf("line %d: unterminated quote", line)
		}
		return strings.ReplaceAll(s[1:len(s)-1], "''", "'"), nil
	case s == "true", s == "false":
		return s == "true", nil
	case s == "null", s == "~":
		return nil, nil
	case yamlNumber.MatchString(s):
		// YAML would read these as numbers; the API's examples hold none
		// that a test compares as strings.
		return json.Number(s), nil
	case strings.ContainsAny(s[:1], "&*!|>%@`") || strings.Contains(s, " #"):
		return nil, fmt.Errorf("line %d: unsupported YAML %q", line, s)
	}
	return s, nil
}
