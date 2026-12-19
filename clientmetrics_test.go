package goserver

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/prometheus/client_golang/prometheus/testutil"
	dto "github.com/prometheus/client_model/go"
)

type fakeRT struct {
	status int
	err    error
}

func (f fakeRT) RoundTrip(req *http.Request) (*http.Response, error) {
	if f.err != nil {
		return nil, f.err
	}
	return &http.Response{StatusCode: f.status, Body: http.NoBody, Request: req}, nil
}

func call(t *testing.T, rt http.RoundTripper, method, url string) {
	t.Helper()
	req, _ := http.NewRequest(method, url, nil)
	if resp, err := rt.RoundTrip(req); err == nil {
		resp.Body.Close()
	}
}

func TestMetricsTransport_StatusCodeAndNamedTarget(t *testing.T) {
	rt := &MetricsTransport{Target: "t-status", Base: fakeRT{status: 503}}
	call(t, rt, http.MethodPost, "http://whatever.example.com/x")
	if got := testutil.ToFloat64(clientRequests.WithLabelValues("t-status", "POST", "503")); got != 1 {
		t.Fatalf("503 count = %v, want 1", got)
	}
}

func TestMetricsTransport_NoResponseIsError(t *testing.T) {
	rt := &MetricsTransport{Target: "t-err", Base: fakeRT{err: errors.New("timeout")}}
	call(t, rt, http.MethodGet, "http://x.platform-dev/")
	if got := testutil.ToFloat64(clientRequests.WithLabelValues("t-err", "GET", "error")); got != 1 {
		t.Fatalf("error count = %v, want 1", got)
	}
	m := &dto.Metric{}
	if err := clientDuration.WithLabelValues("t-err", "GET").(interface{ Write(*dto.Metric) error }).Write(m); err != nil {
		t.Fatal(err)
	}
	if n := m.GetHistogram().GetSampleCount(); n != 1 {
		t.Fatalf("duration samples = %d, want 1", n)
	}
}

func TestMetricsTransport_MethodBounded(t *testing.T) {
	rt := &MetricsTransport{Target: "t-method", Base: fakeRT{status: 200}}
	call(t, rt, "BREW", "http://a.example/")
	if got := testutil.ToFloat64(clientRequests.WithLabelValues("t-method", "OTHER", "200")); got != 1 {
		t.Fatalf("OTHER count = %v, want 1", got)
	}
}

func TestDeriveTarget(t *testing.T) {
	cases := map[string]string{
		"job-service.platform-dev":                             "job-service",
		"scan-service.scantinel-prod.svc":                      "scan-service",
		"conversion-service.fileconvert-dev.svc.cluster.local": "conversion-service",
		"Keycloak-Service.keycloak.svc.":                       "keycloak-service",
		"kubernetes.default.svc":                               "kubernetes",
		"example.com":                                          TargetExternal,
		"api.stripe.com":                                       TargetExternal,
		"job-service":                                          TargetExternal,
		"localhost":                                            TargetExternal,
		"10.0.0.1":                                             TargetExternal,
		"::1":                                                  TargetExternal,
		"a.b.svc.example.com":                                  TargetExternal,
		"bad_label.platform-dev":                               TargetExternal,
		"":                                                     TargetExternal,
	}
	for host, want := range cases {
		if got := deriveTarget(host); got != want {
			t.Errorf("deriveTarget(%q) = %q, want %q", host, got, want)
		}
	}
}

// targetValues returns the distinct target values of the
// http_client_requests_total series on a manager registry whose code passes keep.
func targetValues(t *testing.T, keep func(code string) bool) map[string]bool {
	t.Helper()
	out := map[string]bool{}
	reg := New(Config{}).Registry()
	got, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, mf := range got {
		if mf.GetName() != "http_client_requests_total" {
			continue
		}
		for _, m := range mf.GetMetric() {
			var target, code string
			for _, l := range m.GetLabel() {
				switch l.GetName() {
				case "target":
					target = l.GetValue()
				case "code":
					code = l.GetValue()
				}
			}
			if keep(code) {
				out[target] = true
			}
		}
	}
	return out
}

func TestMetricsTransport_ThousandExternalHostsOneTarget(t *testing.T) {
	rt := &MetricsTransport{Base: fakeRT{status: 299}}
	for i := 0; i < 1000; i++ {
		call(t, rt, http.MethodGet, fmt.Sprintf("https://host%d.example%d.com/p?q=%d", i, i, i))
	}
	got := targetValues(t, func(code string) bool { return code == "299" })
	if len(got) != 1 || !got[TargetExternal] {
		t.Fatalf("targets = %v, want only %q", got, TargetExternal)
	}
}

func TestDeriveTarget_Capped(t *testing.T) {
	derivedMu.Lock()
	derivedTargets = map[string]bool{}
	derivedMu.Unlock()
	seen := map[string]bool{}
	for i := 0; i < 1000; i++ {
		seen[deriveTarget(fmt.Sprintf("svc%d.ns.svc", i))] = true
	}
	if len(seen) != maxDerivedTargets+1 || !seen[TargetExternal] {
		t.Fatalf("distinct targets = %d, want %d plus external", len(seen), maxDerivedTargets)
	}
}

func TestMetricsTransport_RegisteredAndComposes(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Request-ID") != "rid" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusTeapot)
	}))
	defer srv.Close()
	mgr := New(Config{})
	client := &http.Client{Transport: &MetricsTransport{Target: "t-compose", Base: &RequestIDTransport{Base: srv.Client().Transport}}}
	req, _ := http.NewRequest(http.MethodGet, srv.URL, nil)
	req = req.WithContext(context.WithValue(req.Context(), TraceIDKey, "rid"))
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	out, err := testutil.GatherAndCount(mgr.Registry(), "http_client_requests_total")
	if err != nil || out == 0 {
		t.Fatalf("http_client_requests_total not on the manager registry: %d %v", out, err)
	}
	if got := testutil.ToFloat64(clientRequests.WithLabelValues("t-compose", "GET", "418")); got != 1 {
		t.Fatalf("418 count = %v, want 1", got)
	}
}
