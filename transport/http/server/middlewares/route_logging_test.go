// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package middlewares_test

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/altessa-s/go-atlas/transport/http/server/middlewares/auth"
	"github.com/altessa-s/go-atlas/transport/http/server/middlewares/cors"
	"github.com/altessa-s/go-atlas/transport/http/server/middlewares/geoacl"
	"github.com/altessa-s/go-atlas/transport/http/server/middlewares/idempotency"
	"github.com/altessa-s/go-atlas/transport/http/server/middlewares/ipacl"
	"github.com/altessa-s/go-atlas/transport/http/server/middlewares/logger"
	"github.com/altessa-s/go-atlas/transport/http/server/middlewares/securityheaders"
	"github.com/altessa-s/go-atlas/transport/http/server/router"
	"github.com/altessa-s/go-atlas/transport/http/server/router/std"
)

func TestMiddlewareLogsUseRouteTemplates(t *testing.T) {
	t.Parallel()

	const pathMarker = "private-path-marker"
	const queryMarker = "private-query-marker"
	const target = "/items/" + pathMarker
	for _, tc := range []struct {
		name, message string
		middleware    func(*slog.Logger) router.Middleware
	}{
		{"auth", "token extraction failed", func(l *slog.Logger) router.Middleware {
			return auth.Middleware(auth.WithLogger(l))
		}},
		{"cors", "origin not allowed", func(l *slog.Logger) router.Middleware {
			return cors.Middleware(cors.WithLogger(l), cors.WithAllowedOrigins("https://allowed.example"))
		}},
		{"geoacl", "no valid client IP", func(l *slog.Logger) router.Middleware {
			return geoacl.Middleware(nil, nil, geoacl.WithLogger(l))
		}},
		{"idempotency", "no idempotency key found", func(l *slog.Logger) router.Middleware {
			return idempotency.Middleware(nil, idempotency.WithLogger(l))
		}},
		{"ipacl", "no valid client IP", func(l *slog.Logger) router.Middleware {
			return ipacl.Middleware(nil, ipacl.WithLogger(l))
		}},
		{"logger", "request completed", func(l *slog.Logger) router.Middleware {
			return logger.Middleware(logger.Slog(l), logger.WithLogClientDetails(true), logger.WithLogQuery())
		}},
		{"securityheaders", "ignored", func(l *slog.Logger) router.Middleware {
			return securityheaders.Middleware(securityheaders.WithLogger(l), securityheaders.WithIgnorePaths(target))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var logs bytes.Buffer
			log := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
			rt := std.New()
			rt.Use(tc.middleware(log))
			rt.HandleFunc("POST /items/{id}", func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusOK)
			})

			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, target+"?token="+queryMarker, nil)
			req.Header.Set("Origin", "https://blocked.example")
			rt.ServeHTTP(httptest.NewRecorder(), req)

			require.Contains(t, logs.String(), tc.message)
			require.Contains(t, logs.String(), "path=/items/{id}")
			require.NotContains(t, logs.String(), pathMarker)
			require.NotContains(t, logs.String(), queryMarker)
		})
	}
}
