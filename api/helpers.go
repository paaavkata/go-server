package api

import (
	"net/http"
	"slices"
	"strconv"

	"github.com/labstack/echo/v4"
	logger "github.com/paaavkata/go-logger"
)

// Response is the standard envelope.
type Response struct {
	Status  string      `json:"status"`
	Message string      `json:"message"`
	Data    interface{} `json:"data,omitempty"`
}

func statusOf(code int) string {
	if code >= 400 {
		return "error"
	}
	return "success"
}

// OK answers 200 with the envelope.
func OK(c echo.Context, msg string, data interface{}) error {
	return c.JSON(http.StatusOK, Response{Status: "success", Message: msg, Data: data})
}

// Created answers 201 with the envelope.
func Created(c echo.Context, msg string, data interface{}) error {
	return c.JSON(http.StatusCreated, Response{Status: "success", Message: msg, Data: data})
}

// Fail answers status with msg. err is logged with the request id (Error for
// 5xx, Warning below) and never sent to the client. status is "error" for every
// code >= 400, with or without err.
func Fail(c echo.Context, status int, msg string, err error) error {
	if err != nil {
		f := map[string]interface{}{"message": msg, "error": err.Error(), "status": status, "path": c.Request().URL.Path}
		if status >= 500 {
			logger.ErrorfMap(c.Request().Context(), f)
		} else {
			logger.WarningfMap(c.Request().Context(), f)
		}
	}
	return c.JSON(status, Response{Status: statusOf(status), Message: msg})
}

// PageParams is the parsed query vocabulary of a list endpoint.
type PageParams struct {
	Page      int    `json:"page"`
	PageSize  int    `json:"page_size"`
	SortBy    string `json:"sort_by"`
	SortOrder string `json:"sort_order"` // "asc" (default) or "desc"
}

// Offset is the SQL offset of the page.
func (p PageParams) Offset() int { return (p.Page - 1) * p.PageSize }

// Page parses page (from 1), page_size (default 10, max 100), sort_by and
// sort_order. A sort_by outside allowedSort falls back to defaultSort.
func Page(c echo.Context, allowedSort []string, defaultSort string) PageParams {
	p := PageParams{Page: 1, PageSize: 10, SortBy: defaultSort, SortOrder: "asc"}
	if n, err := strconv.Atoi(c.QueryParam("page")); err == nil && n > 0 {
		p.Page = n
	}
	if n, err := strconv.Atoi(c.QueryParam("page_size")); err == nil && n > 0 {
		p.PageSize = min(n, 100)
	}
	if s := c.QueryParam("sort_by"); slices.Contains(allowedSort, s) {
		p.SortBy = s
	}
	if c.QueryParam("sort_order") == "desc" {
		p.SortOrder = "desc"
	}
	return p
}

// ListData is the list shape of data.
type ListData[T any] struct {
	Items    []T `json:"items"`
	Total    int `json:"total"`
	Page     int `json:"page"`
	PageSize int `json:"page_size"`
}

// List builds the list shape; a nil slice becomes an empty array.
func List[T any](items []T, total int, p PageParams) ListData[T] {
	if items == nil {
		items = []T{}
	}
	return ListData[T]{Items: items, Total: total, Page: p.Page, PageSize: p.PageSize}
}
