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
	"github.com/goccy/go-yaml"
)

func loadOpenAPI(t *testing.T) map[string]any {
	t.Helper()
	src, err := os.ReadFile("../../api/openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	b, err := yaml.YAMLToJSON(src)
	if err != nil {
		t.Fatalf("api/openapi.yaml: %v", err)
	}
	var doc map[string]any
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatalf("api/openapi.yaml: %v", err)
	}
	return doc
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

func thousands(n int) string {
	s := strconv.Itoa(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

type example struct {
	name   string
	input  any
	status int
	output any
}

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
