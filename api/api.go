// Package api is the shared HTTP bootstrap of every platform service: one
// ordered middleware pipeline, the JSON error handler, Swagger exposure and the
// response helpers. See openspec change api-standard-tooling, design D3 and D4.
package api

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/labstack/echo/v4"
	"github.com/labstack/echo/v4/middleware"
	logger "github.com/paaavkata/go-logger"
	"github.com/paaavkata/go-middleware/identity"
	goserver "github.com/paaavkata/go-server"
	goswagger "github.com/paaavkata/go-swagger"
	echoSwagger "github.com/swaggo/echo-swagger"
	"github.com/swaggo/swag"
)

// Options configures New.
type Options struct {
	Service   string        // service name, identity metric label
	BasePath  string        // gateway prefix, e.g. "/api/usage"
	Docs      *swag.Spec    // generated docs.SwaggerInfo; nil disables Swagger
	AppID     AppIDResolver // AppIDFromHeader or AppIDFixed(id); nil skips resolution
	BodyLimit string        // default "1M"; "none" disables the global limit
	// IdentitySkipper exempts matching requests from identity verification. Only for
	// endpoints that verify a third-party credential themselves (webhooks, CI tokens).
	IdentitySkipper func(echo.Context) bool
}

// New returns an Echo instance with the fixed pipeline: request id (Pre),
// access log, recovery, HTTP metrics, identity, body limit, app id. The access
// log wraps recovery (as ServeEcho always did) so a panic still produces its
// access line with status 500. No CORS: the gateway answers preflight.
func New(mgr *goserver.Manager, o Options) *echo.Echo {
	e := echo.New()
	e.HideBanner = true
	e.HidePort = true
	e.IPExtractor = echo.ExtractIPFromXFFHeader()
	e.HTTPErrorHandler = errorHandler

	e.Pre(goserver.EchoRequestIDMiddleware())
	e.Use(goserver.EchoAccessLogMiddleware())
	e.Use(goserver.EchoRecoverMiddleware())
	e.Use(mgr.EchoMetricsMiddleware())
	idmw := identity.Middleware(identity.Config{Service: o.Service, Registerer: mgr.Registry()})
	if o.IdentitySkipper != nil {
		skip := o.IdentitySkipper
		e.Use(func(next echo.HandlerFunc) echo.HandlerFunc {
			verified := idmw(next)
			return func(c echo.Context) error {
				if skip(c) {
					return next(c)
				}
				return verified(c)
			}
		})
	} else {
		e.Use(idmw)
	}
	limit := o.BodyLimit
	if limit == "" {
		limit = "1M"
	}
	if limit != "none" { // "none": the service sets limits per route (uploads)
		e.Use(middleware.BodyLimit(limit))
	}
	if o.AppID != nil {
		e.Use(appIDMiddleware(o.AppID))
	}
	goserver.MarkPipelineInstalled(e)

	if o.Docs != nil {
		mgr.HandleObservability("/apidoc.json", apiDocHandler(o.Docs, o.BasePath))
	}
	if o.Docs != nil && goswagger.Enabled() {
		goswagger.Configure(o.Docs, mgr.Config().AppPort, o.BasePath)
		e.GET("/swagger/*", echoSwagger.EchoWrapHandler(echoSwagger.InstanceName(o.Docs.InstanceName())))
	}
	return e
}

// errorHandler answers every framework-level failure with the envelope and a
// fixed sentence. The error text goes to the log only.
func errorHandler(err error, c echo.Context) {
	if c.Response().Committed {
		return
	}
	code := http.StatusInternalServerError
	if he, ok := err.(*echo.HTTPError); ok {
		code = he.Code
	}
	if code >= 500 {
		logger.ErrorfMap(c.Request().Context(), map[string]interface{}{
			"message": "http error", "error": err.Error(), "path": c.Request().URL.Path,
		})
	}
	msg := "internal server error"
	if code < 500 {
		msg = strings.ToLower(http.StatusText(code))
		if msg == "" {
			msg = "request failed"
		}
	}
	if c.Request().Method == http.MethodHead {
		_ = c.NoContent(code)
		return
	}
	_ = c.JSON(code, Response{Status: statusOf(code), Message: msg})
}

// apiDocHandler serves the document in every environment, on the observability
// port only, with basePath forced to the gateway prefix.
func apiDocHandler(spec *swag.Spec, basePath string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var d map[string]json.RawMessage
		if err := json.Unmarshal([]byte(spec.ReadDoc()), &d); err != nil {
			http.Error(w, "document unavailable", http.StatusInternalServerError)
			return
		}
		bp, _ := json.Marshal(strings.TrimRight(basePath, "/"))
		d["basePath"] = bp
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(d)
	})
}
