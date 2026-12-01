package api

import (
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/labstack/echo/v4"
	logger "github.com/paaavkata/go-logger"
	goserver "github.com/paaavkata/go-server"
	"github.com/spf13/viper"
	"github.com/swaggo/swag"
)

const testDoc = `{"swagger":"2.0","info":{"title":"t","version":"1"},"basePath":"{{.BasePath}}","paths":{}}`

func newSpec(name string) *swag.Spec {
	s := &swag.Spec{InfoInstanceName: name, SwaggerTemplate: testDoc}
	swag.Register(name, s)
	return s
}

// captureLogs points go-logger at a temp file for the duration of the test.
func captureLogs(t *testing.T) func() string {
	t.Helper()
	f, err := os.CreateTemp(t.TempDir(), "log")
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdout
	os.Stdout = f
	logger.Init("info", "plain", "t", "test", false, true, false, nil, nil)
	os.Stdout = old
	return func() string { b, _ := os.ReadFile(f.Name()); return string(b) }
}

func do(e *echo.Echo, method, path string, hdr map[string]string, body io.Reader) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, body)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	return rec
}

func envelope(t *testing.T, rec *httptest.ResponseRecorder) Response {
	t.Helper()
	var r Response
	if err := json.Unmarshal(rec.Body.Bytes(), &r); err != nil {
		t.Fatalf("body %q: %v", rec.Body.String(), err)
	}
	return r
}

func TestPipelineAndErrorHandler(t *testing.T) {
	viper.Set("ENV", "dev")
	read := captureLogs(t)
	mgr := goserver.New(goserver.Config{ServiceName: "svc"})
	e := New(mgr, Options{Service: "svc", BasePath: "/api/svc", AppID: AppIDFromHeader, BodyLimit: "10"})
	e.GET("/v1/ok", func(c echo.Context) error { return OK(c, "fine", AppID(c)) })
	e.POST("/v1/body", func(c echo.Context) error { _, err := io.ReadAll(c.Request().Body); return err })
	e.GET("/v1/panic", func(c echo.Context) error { panic("secret-boom") })
	e.GET("/v1/err", func(c echo.Context) error { return errors.New("secret-db-error") })
	e.GET("/v1/teapot", func(c echo.Context) error { return echo.NewHTTPError(418, "secret detail") })
	app := map[string]string{"X-App-Id": "a1"}

	cases := []struct {
		name, method, path string
		body               string
		want               int
		msg                string
	}{
		{"unknown route", "GET", "/v1/nope", "", 404, "not found"},
		{"wrong method", "DELETE", "/v1/ok", "", 405, "method not allowed"},
		{"too large", "POST", "/v1/body", strings.Repeat("x", 100), 413, "request entity too large"},
		{"panic", "GET", "/v1/panic", "", 500, "internal server error"},
		{"plain error", "GET", "/v1/err", "", 500, "internal server error"},
		{"http error", "GET", "/v1/teapot", "", 418, "i'm a teapot"},
	}
	for _, tc := range cases {
		rec := do(e, tc.method, tc.path, mergeHdr(app, map[string]string{"Content-Length": itoa(len(tc.body))}), strings.NewReader(tc.body))
		r := envelope(t, rec)
		if rec.Code != tc.want || r.Status != "error" || r.Message != tc.msg {
			t.Errorf("%s: got %d %+v", tc.name, rec.Code, r)
		}
		if strings.Contains(rec.Body.String(), "secret") {
			t.Errorf("%s: leaked internal text: %s", tc.name, rec.Body.String())
		}
		if rec.Header().Get(echo.HeaderXRequestID) == "" {
			t.Errorf("%s: no request id", tc.name)
		}
	}

	// Order probe: request id is set and the handler sees the app id.
	rec := do(e, "GET", "/v1/ok", app, nil)
	if rec.Code != 200 || envelope(t, rec).Data != "a1" || rec.Header().Get(echo.HeaderXRequestID) == "" {
		t.Fatalf("ok route: %d %s", rec.Code, rec.Body.String())
	}

	// One access line per request, including the panic (access log wraps recovery).
	logs := read()
	if got, want := strings.Count(logs, `"message":"access"`), len(cases)+1; got != want {
		t.Fatalf("access lines = %d, want %d\n%s", got, want, logs)
	}
	if !strings.Contains(logs, "panic recovered") {
		t.Fatal("panic not logged")
	}
}

func mergeHdr(a, b map[string]string) map[string]string {
	m := map[string]string{}
	for k, v := range a {
		m[k] = v
	}
	for k, v := range b {
		m[k] = v
	}
	return m
}

func itoa(n int) string { b, _ := json.Marshal(n); return string(b) }

// Probe: a middleware registered by the service runs after the fixed pipeline
// (request id and app id are already available to it).
func TestServiceMiddlewareRunsAfterPipeline(t *testing.T) {
	mgr := goserver.New(goserver.Config{ServiceName: "svc"})
	e := New(mgr, Options{Service: "svc", AppID: AppIDFixed("fixed")})
	var seenID, seenApp string
	e.Use(func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			seenID = c.Request().Header.Get(echo.HeaderXRequestID)
			seenApp = AppID(c)
			return next(c)
		}
	})
	e.GET("/v1/x", func(c echo.Context) error { return OK(c, "", nil) })
	do(e, "GET", "/v1/x", nil, nil)
	if seenID == "" || seenApp != "fixed" {
		t.Fatalf("id=%q app=%q", seenID, seenApp)
	}
}

func TestServeEchoDoesNotDoubleInstall(t *testing.T) {
	read := captureLogs(t)
	mgr := goserver.New(goserver.Config{ServiceName: "svc"})
	e := New(mgr, Options{Service: "svc"})
	e.GET("/v1/x", func(c echo.Context) error { return OK(c, "", nil) })
	mgr.ServeEcho(e, ":0")
	do(e, "GET", "/v1/x", nil, nil)
	if n := strings.Count(read(), `"message":"access"`); n != 1 {
		t.Fatalf("access lines = %d, want 1", n)
	}
}

func TestAppIDModes(t *testing.T) {
	mgr := goserver.New(goserver.Config{ServiceName: "svc"})
	h := New(mgr, Options{Service: "svc", AppID: AppIDFromHeader})
	f := New(mgr, Options{Service: "svc", AppID: AppIDFixed("fc")})
	for _, e := range []*echo.Echo{h, f} {
		e.GET("/v1/x", func(c echo.Context) error { return OK(c, "", AppID(c)) })
		e.GET("/livez", func(c echo.Context) error { return OK(c, "", nil) })
	}
	if rec := do(h, "GET", "/v1/x", nil, nil); rec.Code != 400 || envelope(t, rec).Status != "error" {
		t.Errorf("header mode, missing: %d", rec.Code)
	}
	if rec := do(h, "GET", "/v1/x", map[string]string{"X-App-Id": "z"}, nil); rec.Code != 200 || envelope(t, rec).Data != "z" {
		t.Errorf("header mode ok: %d %s", rec.Code, rec.Body)
	}
	if rec := do(h, "GET", "/livez", nil, nil); rec.Code != 200 {
		t.Errorf("exempt path: %d", rec.Code)
	}
	if rec := do(f, "GET", "/v1/x", nil, nil); rec.Code != 200 || envelope(t, rec).Data != "fc" {
		t.Errorf("fixed, no header: %d %s", rec.Code, rec.Body)
	}
	if rec := do(f, "GET", "/v1/x", map[string]string{"X-App-Id": "fc"}, nil); rec.Code != 200 {
		t.Errorf("fixed, same header: %d", rec.Code)
	}
	if rec := do(f, "GET", "/v1/x", map[string]string{"X-App-Id": "other"}, nil); rec.Code != 400 {
		t.Errorf("fixed, differing header: %d", rec.Code)
	}
}

func TestHelpers(t *testing.T) {
	e := echo.New()
	ctx := func(q string) echo.Context {
		return e.NewContext(httptest.NewRequest("GET", "/?"+q, nil), httptest.NewRecorder())
	}
	allowed := []string{"created_at", "name"}
	if p := Page(ctx(""), allowed, "created_at"); p != (PageParams{1, 10, "created_at", "asc"}) {
		t.Errorf("defaults: %+v", p)
	}
	if p := Page(ctx("page_size=5000&page=3&sort_by=name&sort_order=desc"), allowed, "created_at"); p != (PageParams{3, 100, "name", "desc"}) || p.Offset() != 200 {
		t.Errorf("clamp: %+v", p)
	}
	if p := Page(ctx("sort_by=drop_table&page=-1&page_size=x"), allowed, "created_at"); p.SortBy != "created_at" || p.Page != 1 || p.PageSize != 10 {
		t.Errorf("fallback: %+v", p)
	}

	c := ctx("")
	_ = Fail(c, 404, "nope", nil)
	rec := c.Response().Writer.(*httptest.ResponseRecorder)
	if r := envelope(t, rec); rec.Code != 404 || r.Status != "error" || r.Message != "nope" {
		t.Errorf("fail nil err: %+v", r)
	}
	c = ctx("")
	_ = Fail(c, 500, "internal error", errors.New("pg: secret"))
	rec = c.Response().Writer.(*httptest.ResponseRecorder)
	if strings.Contains(rec.Body.String(), "secret") {
		t.Error("Fail leaked err")
	}
	c = ctx("")
	_ = Created(c, "made", 1)
	if rec := c.Response().Writer.(*httptest.ResponseRecorder); rec.Code != 201 || envelope(t, rec).Status != "success" {
		t.Errorf("created: %d", rec.Code)
	}

	b, _ := json.Marshal(List[int](nil, 0, PageParams{Page: 1, PageSize: 10}))
	if string(b) != `{"items":[],"total":0,"page":1,"page_size":10}` {
		t.Errorf("list: %s", b)
	}
}

func TestSwaggerOffInProdAndBasePathInDev(t *testing.T) {
	mgr := goserver.New(goserver.Config{ServiceName: "svc"})
	has := func(e *echo.Echo) bool {
		for _, r := range e.Routes() {
			if strings.HasPrefix(r.Path, "/swagger") {
				return true
			}
		}
		return false
	}

	viper.Set("ENV", "prod")
	if has(New(mgr, Options{Service: "svc", BasePath: "/api/svc", Docs: newSpec("t-prod")})) {
		t.Error("prod registered /swagger")
	}

	viper.Set("ENV", "dev")
	viper.Set("HOST", "example.test")
	spec := newSpec("t-dev")
	e := New(mgr, Options{Service: "svc", BasePath: "/api/svc/", Docs: spec})
	if !has(e) || spec.BasePath != "/api/svc" {
		t.Errorf("dev: routes=%v basePath=%q", has(e), spec.BasePath)
	}
	rec := do(e, "GET", "/swagger/doc.json", nil, nil)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"basePath": "/api/svc"`) && !strings.Contains(rec.Body.String(), `"basePath":"/api/svc"`) {
		t.Errorf("doc.json: %d %s", rec.Code, rec.Body)
	}
}

func TestAPIDocOnObservabilityPortInProd(t *testing.T) {
	viper.Set("ENV", "prod")
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	port := strings.Split(ln.Addr().String(), ":")[1]
	ln.Close()
	mgr := goserver.New(goserver.Config{ServiceName: "svc", MetricsPort: port})
	New(mgr, Options{Service: "svc", BasePath: "/api/svc", Docs: newSpec("t-obs")})
	mgr.StartObservability()
	var resp *http.Response
	var err error
	for i := 0; i < 50; i++ {
		if resp, err = http.Get("http://127.0.0.1:" + port + "/apidoc.json"); err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var d struct{ BasePath string }
	_ = json.NewDecoder(resp.Body).Decode(&d)
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "application/json" || d.BasePath != "/api/svc" {
		t.Errorf("apidoc: %d %s %q", resp.StatusCode, resp.Header.Get("Content-Type"), d.BasePath)
	}
}
