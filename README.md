# go-server

Shared server-lifecycle library for the platform's Go microservices.

- Import path: `github.com/paaavkata/go-server` (package `goserver`).
- Latest tag and consumers: see [../README.md](../README.md).

It standardizes the production-readiness contract:

- **Two ports**: business API on `APP_PORT` (default `8080`); observability on `METRICS_PORT`
  (default `9090`) — the latter is **never** exposed via public ingress.
- **Probes** on the observability port: `/livez` (process-only liveness checks; stays 200
  while draining so the kubelet never restarts a pod mid-drain), `/readyz` (dependency checks,
  503 while draining), `/startupz` (200 once init done). The nats-consumer-self-heal change
  plans a liveness watchdog branch in the same `/livez` handler; it does not change the drain
  rule.
- **Panic recovery**: `ServeEcho` registers `EchoRecoverMiddleware()` (v0.4.0). A handler
  panic is logged as one structured error line (`message=panic recovered`, panic, method,
  path, stack, trace_id) and answered with `500 {"status":"error","message":"internal server
  error"}`; the process keeps serving. A service-level `echo/middleware.Recover()` is now
  redundant but harmless (it handles the panic first).
- **Metrics** at `/metrics`: Go runtime + process collectors + HTTP middleware
  (`http_requests_total`, `http_request_duration_seconds`, `http_requests_in_flight` by
  `{method, route, code}`), and outbound calls made through `MetricsTransport`
  (`http_client_requests_total`, `http_client_request_duration_seconds`, v0.7.0).
- **Request id**: `X-Request-ID` echoed or generated on every `ServeEcho` request and logged
  as `trace_id`; `RequestIDTransport` forwards it on outbound calls.
- **Graceful shutdown**: SIGTERM → readiness 503 → wait for endpoint removal → drain in-flight
  HTTP → run shutdown hooks (LIFO) → close observability server, bounded by `ShutdownGrace`.

## Config (env)

| Env | Default | Meaning |
|---|---|---|
| `APP_PORT` | `8080` | Business API port |
| `METRICS_PORT` | `9090` | Observability port (livez/readyz/startupz/metrics) |
| `SHUTDOWN_GRACE_SECONDS` | `22` | Hard bound on the whole shutdown sequence |
| `READINESS_DRAIN_SECONDS` | `5` | Wait after flipping 503 so endpoint removal propagates |
| `CHECK_TIMEOUT_SECONDS` | `2` | Per-readiness/liveness-check timeout |
| `HTTP_READ_HEADER_TIMEOUT_SECONDS` | `10` | `ServeEcho` server: time to receive request headers |
| `HTTP_READ_TIMEOUT_SECONDS` | `30` | `ServeEcho` server: time to receive the whole request |
| `HTTP_WRITE_TIMEOUT_SECONDS` | `120` | `ServeEcho` server: time to write the response. Set `0` for streaming / large downloads / WebSockets |
| `HTTP_IDLE_TIMEOUT_SECONDS` | `120` | `ServeEcho` server: keep-alive idle time |

Shutdown budget rule: `READINESS_DRAIN_SECONDS + SHUTDOWN_GRACE_SECONDS` must stay at
least 3s below the chart's `terminationGracePeriodSeconds` (default 30s), or late hooks
are SIGKILLed. Defaults: 5 + 22 = 27. Raise both together. `0` on an HTTP timeout
disables it; unset or invalid takes the default.

## HTTP service (Echo)

```go
mgr := goserver.FromViper("file-service")
mgr.StartObservability()

mgr.AddReadinessCheck("postgres", func(ctx context.Context) error { return db.PingContext(ctx) })
mgr.AddReadinessCheck("nats", func(ctx context.Context) error { return producer.Ping(ctx) })

e := echo.New()
e.Use(mgr.EchoMetricsMiddleware())
// ... register routes ...

mgr.SetStarted() // after migrations / warm-up

// ServeEcho wraps e in an http.Server with the HTTP_* timeouts (never use
// bare e.Start: it has no timeouts).
mgr.Run(mgr.ServeEcho(e, ":"+mgr.Config().AppPort))
```

## Request id (X-Request-ID / trace_id)

`ServeEcho` also registers `EchoAccessLogMiddleware()` (v0.3.1): one JSON line per
request (`message=access`, method, path, status, bytes, latency_ms, remote_ip,
user_agent) written through go-logger with the request context, so it carries
`trace_id`. Handlers that want the id on their own lines use `logger.InfofMap(ctx, ...)`.

`ServeEcho` registers `goserver.EchoRequestIDMiddleware()` with `e.Pre`, so every request
served through it:

- echoes an incoming `X-Request-ID` on the response, or generates one when absent;
- stores the id in the request context under the plain string key `"trace_id"`
  (`goserver.TraceIDKey`), which go-logger's `*Map(ctx, ...)` functions (`InfofMap` etc.) emit as `trace_id`.
  Pass `c.Request().Context()` down from handlers so the id reaches the logs.

Outbound service-to-service calls forward the same id with `RequestIDTransport`
(nil `Base` means `http.DefaultTransport`; an explicitly set `X-Request-ID` is left alone):

```go
client := &http.Client{Transport: &goserver.RequestIDTransport{Base: http.DefaultTransport}}
req, _ := http.NewRequestWithContext(c.Request().Context(), http.MethodGet, url, nil)
```

## Outbound HTTP metrics (v0.7.0)

`MetricsTransport` is an `http.RoundTripper` that counts every call it carries:

| Metric | Labels |
|---|---|
| `http_client_requests_total` | `target`, `method`, `code` (status code, or `error` when the call ends without a response) |
| `http_client_request_duration_seconds` (histogram, default buckets, until the response headers or the error) | `target`, `method` |

The metrics are package level and every `Manager` registers them on `Registry()`, so a client
built deep inside a service needs no Manager. Nil `Base` means `http.DefaultTransport`. It
composes with `RequestIDTransport`, `identity.Transport` and a go-safedial transport. It never
wraps `http.DefaultTransport` globally.

```go
// in-cluster service: forward the request id too
client := &http.Client{Timeout: 5 * time.Second, Transport: &goserver.MetricsTransport{
	Target: "job-service", Base: &goserver.RequestIDTransport{}}}

// third party
client := &http.Client{Timeout: 10 * time.Second, Transport: &goserver.MetricsTransport{Target: "telegram"}}

// go-safedial client: wrap its transport
c := safedial.NewHTTPClient(cfg)
c.Transport = &goserver.MetricsTransport{Target: "webhook", Base: c.Transport}
```

`target` rule, in this order:

1. `Target`, a fixed name chosen in code (the service or vendor the client talks to). Never a
   host, URL or user input. Set it on every client that can reach a user-supplied host.
2. When `Target` is empty, `<svc>` of an in-cluster host: `<svc>.<namespace>.svc`,
   `<svc>.<namespace>.svc.cluster.local`, or `<svc>.<namespace>` where `<namespace>` is a
   namespace of the platform cluster (`platform-*`, `fileconvert-*`, `scantinel-*`, `jobs-*`,
   `data-*` for dev and prod, `keycloak`, `mail`, `infra`, `observability`, `argo-workflows`,
   `argocd`, `default`, `kube-system`). `<svc>` and `<namespace>` must be DNS labels. At most
   64 distinct derived names per process; later new ones count as `external`.
3. Otherwise `external` (`goserver.TargetExternal`): IP addresses, single-label hosts,
   `localhost`, any public domain.

`method` is one of the nine standard methods; anything else is `OTHER`.

## HTTP + NATS consumer

Register the consumer-stop and resource closes as shutdown hooks (they run LIFO):

```go
mgr.OnShutdown("postgres", func(ctx context.Context) error { return db.Close() })
mgr.OnShutdown("nats-consumer", func(ctx context.Context) error { return consumer.Close() })
// nats-consumer stops first, postgres closes last.
```

## Pure worker (no business HTTP server)

```go
mgr := goserver.FromViper("k8s-scheduler")
mgr.StartObservability()
ctx, cancel := context.WithCancel(context.Background())
mgr.OnShutdown("consumer", func(context.Context) error { cancel(); return nil })
mgr.SetStarted()
go consumer.Run(ctx)
mgr.RunWorker(ctx)
```

## Custom metrics

```go
myCounter := prometheus.NewCounter(prometheus.CounterOpts{Name: "jobs_processed_total"})
mgr.Registry().MustRegister(myCounter)
```

## Chart wiring

Probes target the observability port; `service-deployment-helm-chart` (see its README for the current version) renders the
`metrics` port and the three probes by default (since 1.3.0), and a `ServiceMonitor` when
`serviceMonitor.enabled` is set.

## Package `api`: standard HTTP bootstrap

`github.com/paaavkata/go-server/api` builds the Echo instance every service uses. Only this
sub-package imports `go-middleware` and `go-swagger`; importing the root package stays light.

`api.New` installs, in order: request id (Pre), access log (one line per request), recovery,
HTTP metrics, `identity.Middleware`, body limit (default `1M`), app id resolution. The access log
wraps recovery so a panic still gets its access line. It also sets the XFF IP extractor and a JSON
error handler (404, 405, 413, panic and any `echo.HTTPError` answer `{status:"error",message,data}`
with a fixed sentence, never the error text), and serves `/swagger/*` when `ENV` is not `prod`.
There is no CORS. `mgr.ServeEcho` does not add its own three middlewares to such an instance.
In every environment, including prod, `GET /apidoc.json` on the observability port returns the
document with `basePath` set to `Options.BasePath` (port 9090 is not routed by any ingress).

```go
e := api.New(mgr, api.Options{
	Service:  "usage-service",
	BasePath: "/api/usage",
	Docs:     docs.SwaggerInfo,
	AppID:    api.AppIDFromHeader, // or api.AppIDFixed("scantinel")
})
v1 := e.Group("/v1")
v1.GET("/things", func(c echo.Context) error {
	p := api.Page(c, []string{"created_at", "name"}, "created_at")
	items, total, err := repo.List(c.Request().Context(), api.AppID(c), p)
	if err != nil {
		return api.Fail(c, 500, "internal error", err) // err is logged, never sent
	}
	return api.OK(c, "things", api.List(items, total, p))
})
mgr.Run(mgr.ServeEcho(e, ":"+mgr.Config().AppPort))
```

Helpers: `api.OK`, `api.Created`, `api.Fail` (`status` is `error` for every code of 400 or above),
`api.Page` (`page` from 1, `page_size` default 10 and maximum 100, `sort_by` outside the allowed
list falls back to the default, `sort_order` `asc` default), `api.List`.

### `api/apitest`

```go
func TestConformance(t *testing.T) {
	apitest.AssertConformance(t, e, docs.SwaggerInfo, apitest.Options{
		BasePath: "/api/usage", NaturalKeys: []string{"role"}, Singletons: []string{"/v1/branding"},
	})
}
```

Checks: route set under `/v1` equals the document operations, `basePath` equals `Options.BasePath`
without trailing slash, every operation has `x-required-permission`, every path matches the path
grammar (kebab-case segments, `{<x>_uid}` or listed natural keys, no `admin`, `internal`, `search`,
`list`, `mine`, no trailing slash or colon; `Exceptions` lists paths exempt from this check), and
every list `GET` (path not ending in a parameter, not in `Singletons`) declares `page` and
`page_size`. "Actions only on POST" is not mechanically checkable and is left to review.
