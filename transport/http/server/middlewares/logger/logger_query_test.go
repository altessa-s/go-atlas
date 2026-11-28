// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package logger

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"

	slogx "github.com/altessa-s/go-slogx"
)

// queryField runs one request through the middleware and returns the
// http.query field, or "" when it is absent.
func queryField(t *testing.T, target string, opts ...Option) string {
	t.Helper()
	var got string
	lh := LogHandlerFunc(func(_ context.Context, _ string, _ int, fields slogx.Fields) {
		for _, f := range fields {
			if f.Key == FieldKeyHTTPQuery {
				got, _ = f.Value.(string)
			}
		}
	})
	h := Middleware(lh, opts...)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, target, nil))
	return got
}

func TestLogQuery(t *testing.T) {
	t.Parallel()

	redact := WithRedactQueryParams("access_token", "code")
	tests := []struct {
		name   string
		target string
		opts   []Option
		want   string
	}{
		{"off by default", "/cb?code=private-query-marker", nil, ""},
		{"redacted", "/cb?private-query-name=private-query-marker", []Option{WithLogQuery()}, RedactedQueryValue},
		{"no query", "/cb", []Option{WithLogQuery()}, ""},
		{"legacy redaction option", "/cb?code=abc&private-query-name=private-query-marker", []Option{WithLogQuery(), redact}, RedactedQueryValue},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tc.want, queryField(t, tc.target, tc.opts...))
		})
	}
}

func TestSeeOtherLoggedByDefault(t *testing.T) {
	t.Parallel()

	for _, code := range []int{http.StatusSeeOther, http.StatusTemporaryRedirect, http.StatusPermanentRedirect} {
		require.True(t, DefaultLogStatusCodesSet.Contains(code), code)
	}
}

func TestSlogWithLevels(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	l := slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	lh := SlogWithLevels(l, map[int]slog.Level{http.StatusUnauthorized: slog.LevelInfo, http.StatusNotFound: slog.LevelDebug})

	level := func(code int) string {
		buf.Reset()
		lh.Log(t.Context(), "request completed", code, nil)
		var entry struct{ Level string }
		require.NoError(t, json.Unmarshal(buf.Bytes(), &entry))
		return entry.Level
	}
	require.Equal(t, "INFO", level(http.StatusUnauthorized), "override")
	require.Equal(t, "DEBUG", level(http.StatusNotFound), "override")
	require.Equal(t, "ERROR", level(http.StatusForbidden), "default mapping")
	require.Equal(t, "WARN", level(http.StatusConflict), "default mapping")
	require.Equal(t, "ERROR", level(http.StatusInternalServerError), "default mapping")
}
