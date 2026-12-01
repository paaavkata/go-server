package api

import (
	"strings"

	"github.com/labstack/echo/v4"
	"github.com/paaavkata/go-middleware/appid"
)

// AppIDResolver returns the application id of a request, or a non-empty
// problem that becomes a 400.
type AppIDResolver func(c echo.Context) (appID, problem string)

// AppIDFromHeader takes the gateway-stamped X-App-Id; 400 when missing.
func AppIDFromHeader(c echo.Context) (string, string) {
	if v := c.Request().Header.Get(appid.AppIDHeader); v != "" {
		return v, ""
	}
	return "", "X-App-Id header is required"
}

// AppIDFixed is for application-layer services that serve one application: the
// id is fixed, and a request whose X-App-Id header is present and differs is a 400.
func AppIDFixed(id string) AppIDResolver {
	return func(c echo.Context) (string, string) {
		if v := c.Request().Header.Get(appid.AppIDHeader); v != "" && v != id {
			return "", "X-App-Id does not match this service"
		}
		return id, ""
	}
}

// AppID returns the resolved application id ("" on an exempt route).
func AppID(c echo.Context) string { return appid.AppID(c) }

func appIDExempt(path string) bool {
	switch path {
	case "/livez", "/readyz", "/startupz", "/metrics", "/swagger":
		return true
	}
	return strings.HasPrefix(path, "/swagger/")
}

func appIDMiddleware(r AppIDResolver) echo.MiddlewareFunc {
	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			if appIDExempt(c.Request().URL.Path) {
				return next(c)
			}
			id, problem := r(c)
			if problem != "" {
				return Fail(c, 400, problem, nil)
			}
			c.Set(appid.AppIDContextKey, id)
			return next(c)
		}
	}
}
