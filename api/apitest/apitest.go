// Package apitest checks that the routes registered on an Echo instance and the
// generated Swagger document agree with the path standard (design D1, D5).
package apitest

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/swaggo/swag"
)

// Options configures AssertConformance.
type Options struct {
	BasePath    string   // expected document basePath, e.g. "/api/usage"
	Exceptions  []string // document paths exempt from the grammar check (check 4), e.g. "/v1/legacy"
	NaturalKeys []string // path parameter names allowed without the _uid suffix, e.g. "role"
	Singletons  []string // document paths that are singletons, exempt from the list-parameter check
}

var (
	paramRe   = regexp.MustCompile(`\{([^{}]+)\}`)
	echoParam = regexp.MustCompile(`:([A-Za-z0-9_]+)`)
	kebabRe   = regexp.MustCompile(`^[a-z][a-z0-9]*(-[a-z0-9]+)*$`)
	uidRe     = regexp.MustCompile(`^[a-z][a-z0-9]*(_[a-z0-9]+)*_uid$`)
	forbidden = []string{"admin", "internal", "search", "list", "mine"}
	methods   = []string{"GET", "POST", "PUT", "PATCH", "DELETE"}
)

// AssertConformance runs design D5 checks 1 to 5 and fails t once per problem.
// "Actions only on POST" (D1) is not mechanically checkable (an action and a
// sub-resource look the same in a path) and is left to review.
func AssertConformance(t testing.TB, e *echo.Echo, spec *swag.Spec, o Options) {
	t.Helper()
	for _, p := range problems(e, spec.ReadDoc(), o) {
		t.Error(p)
	}
}

type document struct {
	BasePath string `json:"basePath"`
	Paths    map[string]map[string]struct {
		Parameters []struct {
			Name string `json:"name"`
			In   string `json:"in"`
		} `json:"parameters"`
		Permission json.RawMessage `json:"x-required-permission"`
	} `json:"paths"`
}

func problems(e *echo.Echo, doc string, o Options) []string {
	var d document
	if err := json.Unmarshal([]byte(doc), &d); err != nil {
		return []string{"document is not valid JSON: " + err.Error()}
	}
	var out []string
	add := func(f string, a ...any) { out = append(out, fmt.Sprintf(f, a...)) }

	// 1. route set under /v1 equals document operations.
	routes := map[string]bool{}
	for _, r := range e.Routes() {
		if strings.HasPrefix(r.Path, "/v1") && slices.Contains(methods, r.Method) {
			routes[r.Method+" "+echoParam.ReplaceAllString(r.Path, "{$1}")] = true
		}
	}
	ops := map[string]bool{}
	for path, item := range d.Paths {
		for m := range item {
			if M := strings.ToUpper(m); strings.HasPrefix(path, "/v1") && slices.Contains(methods, M) {
				ops[M+" "+path] = true
			}
		}
	}
	for k := range routes {
		if !ops[k] {
			add("route %s is registered but not in the document", k)
		}
	}
	for k := range ops {
		if !routes[k] {
			add("operation %s is in the document but not registered", k)
		}
	}

	// 2. basePath.
	if d.BasePath != o.BasePath || strings.HasSuffix(d.BasePath, "/") {
		add("basePath is %q, want %q without trailing slash", d.BasePath, o.BasePath)
	}

	for path, item := range d.Paths {
		// 4. grammar.
		if !slices.Contains(o.Exceptions, path) {
			for _, p := range grammar(path, o.NaturalKeys) {
				add("%s: %s", path, p)
			}
		}
		for m, op := range item {
			M := strings.ToUpper(m)
			// 3. permission tag.
			if len(op.Permission) == 0 || string(op.Permission) == `""` || string(op.Permission) == "null" {
				add("%s %s has no x-required-permission", M, path)
			}
			// 5. list parameters.
			if M == "GET" && !strings.HasSuffix(path, "}") && !slices.Contains(o.Singletons, path) {
				has := map[string]bool{}
				for _, p := range op.Parameters {
					if p.In == "query" {
						has[p.Name] = true
					}
				}
				for _, need := range []string{"page", "page_size"} {
					if !has[need] {
						add("GET %s is a list but lacks query parameter %s", path, need)
					}
				}
			}
		}
	}
	sort.Strings(out)
	return out
}

// grammar checks one document path against D1 (check 4).
func grammar(path string, naturalKeys []string) []string {
	var out []string
	if strings.HasSuffix(path, "/") {
		out = append(out, "trailing slash")
	}
	if strings.Contains(path, ":") {
		out = append(out, "colon in path")
	}
	for _, seg := range strings.Split(strings.Trim(path, "/"), "/") {
		if m := paramRe.FindStringSubmatch(seg); m != nil {
			if !uidRe.MatchString(m[1]) && !slices.Contains(naturalKeys, m[1]) {
				out = append(out, fmt.Sprintf("parameter {%s} is not {<singular>_uid} or a listed natural key", m[1]))
			}
			continue
		}
		if slices.Contains(forbidden, seg) {
			out = append(out, fmt.Sprintf("forbidden segment %q", seg))
		}
		if !kebabRe.MatchString(seg) && seg != "v1" {
			out = append(out, fmt.Sprintf("segment %q is not lower-case kebab-case", seg))
		}
	}
	return out
}
