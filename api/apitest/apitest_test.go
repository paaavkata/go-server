package apitest

import (
	"fmt"
	"strings"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/swaggo/swag"
)

func h(echo.Context) error { return nil }

// op builds a document operation; perm "" omits x-required-permission, list adds page params.
func op(perm string, list bool) string {
	s := ""
	if perm != "" {
		s += `"x-required-permission":"` + perm + `"`
	}
	if list {
		if s != "" {
			s += ","
		}
		s += `"parameters":[{"name":"page","in":"query"},{"name":"page_size","in":"query"}]`
	}
	return "{" + s + "}"
}

func doc(base string, paths map[string]string) string {
	var ps []string
	for p, v := range paths {
		ps = append(ps, fmt.Sprintf("%q:%s", p, v))
	}
	return fmt.Sprintf(`{"basePath":%q,"paths":{%s}}`, base, strings.Join(ps, ","))
}

func good() (*echo.Echo, string) {
	e := echo.New()
	e.GET("/v1/scans", h)
	e.POST("/v1/scans", h)
	e.GET("/v1/scans/:scan_uid", h)
	e.POST("/v1/scans/:scan_uid/cancel", h)
	e.GET("/healthz", h) // outside /v1, ignored
	return e, doc("/api/scan", map[string]string{
		"/v1/scans":                   `{"get":` + op("scan.read", true) + `,"post":` + op("scan.write", false) + `}`,
		"/v1/scans/{scan_uid}":        `{"get":` + op("scan.read", false) + `}`,
		"/v1/scans/{scan_uid}/cancel": `{"post":` + op("scan.write", false) + `}`,
	})
}

func TestConformingPasses(t *testing.T) {
	e, d := good()
	if p := problems(e, d, Options{BasePath: "/api/scan"}); len(p) != 0 {
		t.Fatalf("unexpected: %v", p)
	}
	AssertConformance(t, e, &swag.Spec{SwaggerTemplate: d}, Options{BasePath: "/api/scan"})
}

func expect(t *testing.T, e *echo.Echo, d string, o Options, want string) {
	t.Helper()
	p := strings.Join(problems(e, d, o), "\n")
	if !strings.Contains(p, want) {
		t.Fatalf("want problem containing %q, got:\n%s", want, p)
	}
}

func TestCheck1RouteSet(t *testing.T) {
	e, d := good()
	e.GET("/v1/extra", h)
	expect(t, e, d, Options{BasePath: "/api/scan"}, "GET /v1/extra is registered but not in the document")
	e2, _ := good()
	d2 := strings.Replace(d, `"/v1/scans/{scan_uid}/cancel"`, `"/v1/scans/{scan_uid}/stop"`, 1)
	expect(t, e2, d2, Options{BasePath: "/api/scan"}, "is in the document but not registered")
}

func TestCheck2BasePath(t *testing.T) {
	e, d := good()
	expect(t, e, strings.Replace(d, "/api/scan", "/api/scan/", 1), Options{BasePath: "/api/scan/"}, "trailing slash")
	expect(t, e, d, Options{BasePath: "/api/other"}, "basePath is")
}

func TestCheck3Permission(t *testing.T) {
	e, d := good()
	d = strings.Replace(d, `"post":{"x-required-permission":"scan.write"}}`, `"post":{}}`, 1)
	expect(t, e, d, Options{BasePath: "/api/scan"}, "has no x-required-permission")
}

func TestCheck4Grammar(t *testing.T) {
	cases := map[string]string{
		"/v1/file_formats":  "kebab-case",
		"/v1/Files":         "kebab-case",
		"/v1/jobs/{id}":     "not {<singular>_uid}",
		"/v1/admin/scans":   `forbidden segment "admin"`,
		"/v1/files/search":  `forbidden segment "search"`,
		"/v1/files/":        "trailing slash",
		"/v1/reports:build": "colon",
	}
	for path, want := range cases {
		e := echo.New()
		d := doc("/api/x", map[string]string{path: `{"post":` + op("p", false) + `}`})
		expect(t, e, d, Options{BasePath: "/api/x"}, want)
	}
	// natural key and exception are accepted
	e := echo.New()
	e.POST("/v1/roles/:role", h)
	d := doc("/api/x", map[string]string{"/v1/roles/{role}": `{"post":` + op("p", false) + `}`})
	if p := problems(e, d, Options{BasePath: "/api/x", NaturalKeys: []string{"role"}}); len(p) != 0 {
		t.Fatalf("natural key rejected: %v", p)
	}
	if p := grammar("/v1/admin/x", nil); len(p) == 0 {
		t.Fatal("grammar accepted admin")
	}
	e = echo.New()
	e.POST("/v1/admin/x", h)
	d = doc("/api/x", map[string]string{"/v1/admin/x": `{"post":` + op("p", false) + `}`})
	if p := problems(e, d, Options{BasePath: "/api/x", Exceptions: []string{"/v1/admin/x"}}); len(p) != 0 {
		t.Fatalf("exception rejected: %v", p)
	}
}

func TestCheck5ListParameters(t *testing.T) {
	e := echo.New()
	e.GET("/v1/scans", h)
	d := doc("/api/x", map[string]string{"/v1/scans": `{"get":` + op("p", false) + `}`})
	expect(t, e, d, Options{BasePath: "/api/x"}, "lacks query parameter page_size")
	// singleton is exempt
	e = echo.New()
	e.GET("/v1/branding", h)
	d = doc("/api/x", map[string]string{"/v1/branding": `{"get":` + op("p", false) + `}`})
	if p := problems(e, d, Options{BasePath: "/api/x", Singletons: []string{"/v1/branding"}}); len(p) != 0 {
		t.Fatalf("singleton rejected: %v", p)
	}
	expect(t, e, d, Options{BasePath: "/api/x"}, "lacks query parameter page")
}
