package goserver

import (
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

// Outbound HTTP metrics. They are package level so a client built anywhere in a
// service (no Manager at hand) counts into them; every Manager registers them on
// its own registry (newMetricsRegistry), so they show up on /metrics.
var (
	clientRequests = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "http_client_requests_total",
		Help: "Outbound HTTP requests by target, method and status code (code is \"error\" when no response came back).",
	}, []string{"target", "method", "code"})

	clientDuration = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "http_client_request_duration_seconds",
		Help:    "Outbound HTTP request duration in seconds by target and method, until the response headers arrive or the call fails.",
		Buckets: prometheus.DefBuckets,
	}, []string{"target", "method"})
)

// TargetExternal is the target of every call whose host is not an in-cluster
// service name and whose transport has no Target.
const TargetExternal = "external"

// MetricsTransport counts outbound calls in http_client_requests_total and
// http_client_request_duration_seconds. Nil Base means http.DefaultTransport.
// It composes with RequestIDTransport and any other base, for example the
// go-safedial transport:
//
//	client := &http.Client{Timeout: 5 * time.Second, Transport: &goserver.MetricsTransport{
//		Target: "job-service", Base: &goserver.RequestIDTransport{}}}
//
// Target should be a fixed name chosen in code (the service or vendor that the
// client talks to, for example "job-service" or "stripe"). Never put a host,
// URL or user input in it. When Target is empty the target is derived from the
// request host, in this order:
//
//   - `<svc>.<namespace>.svc` or `<svc>.<namespace>.svc.cluster.local`: `<svc>`;
//   - `<svc>.<namespace>` where `<namespace>` is a namespace of the platform
//     cluster (see clusterNamespaces): `<svc>`;
//   - anything else (IP address, single-label host, localhost, public domain):
//     "external".
//
// `<svc>` must be a valid DNS label. At most maxDerivedTargets distinct derived
// names are kept per process; later new names count as "external", so the
// label stays bounded even if a host comes from user input.
type MetricsTransport struct {
	Target string
	Base   http.RoundTripper
}

// RoundTrip implements http.RoundTripper.
func (t *MetricsTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	base := t.Base
	if base == nil {
		base = http.DefaultTransport
	}
	target := t.Target
	if target == "" {
		target = deriveTarget(req.URL.Hostname())
	}
	method := clientMethod(req.Method)

	start := time.Now()
	resp, err := base.RoundTrip(req)
	clientDuration.WithLabelValues(target, method).Observe(time.Since(start).Seconds())
	code := "error"
	if err == nil && resp != nil {
		code = strconv.Itoa(resp.StatusCode)
	}
	clientRequests.WithLabelValues(target, method, code).Inc()
	return resp, err
}

// clientMethod keeps the method label to the standard methods; anything else is
// "OTHER". An empty method is GET, as in net/http.
func clientMethod(m string) string {
	switch m {
	case "":
		return http.MethodGet
	case http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch,
		http.MethodDelete, http.MethodOptions, http.MethodConnect, http.MethodTrace:
		return m
	}
	return "OTHER"
}

// clusterNamespaces are the namespaces whose two-label form `<svc>.<namespace>`
// counts as in-cluster. Any other two-label host (example.com) is external.
var clusterNamespaces = map[string]bool{
	"platform-dev": true, "platform-prod": true,
	"fileconvert-dev": true, "fileconvert-prod": true,
	"scantinel-dev": true, "scantinel-prod": true,
	"jobs-dev": true, "jobs-prod": true,
	"data-dev": true, "data-prod": true,
	"keycloak": true, "mail": true, "infra": true, "observability": true,
	"argo-workflows": true, "argocd": true, "default": true, "kube-system": true,
}

// maxDerivedTargets caps the distinct target values derived from hosts.
const maxDerivedTargets = 64

var (
	derivedMu      sync.Mutex
	derivedTargets = map[string]bool{}
)

func deriveTarget(host string) string {
	svc := inClusterService(host)
	if svc == "" {
		return TargetExternal
	}
	derivedMu.Lock()
	defer derivedMu.Unlock()
	if !derivedTargets[svc] {
		if len(derivedTargets) >= maxDerivedTargets {
			return TargetExternal
		}
		derivedTargets[svc] = true
	}
	return svc
}

// inClusterService returns `<svc>` for an in-cluster host, else "".
func inClusterService(host string) string {
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	if net.ParseIP(host) != nil {
		return ""
	}
	labels := strings.Split(host, ".")
	switch {
	case len(labels) == 3 && labels[2] == "svc",
		len(labels) == 5 && strings.HasSuffix(host, ".svc.cluster.local"),
		len(labels) == 2 && clusterNamespaces[labels[1]]:
	default:
		return ""
	}
	if !isDNSLabel(labels[0]) || !isDNSLabel(labels[1]) {
		return ""
	}
	return labels[0]
}

// isDNSLabel reports an RFC 1123 label: 1 to 63 of [a-z0-9-], no leading or
// trailing hyphen.
func isDNSLabel(s string) bool {
	if len(s) == 0 || len(s) > 63 || s[0] == '-' || s[len(s)-1] == '-' {
		return false
	}
	for _, c := range s {
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' {
			return false
		}
	}
	return true
}
