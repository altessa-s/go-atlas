// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package factory_test

import (
	"bufio"
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/altessa-s/go-nomos/loader"

	"github.com/altessa-s/go-atlas/transport/http/server"
	"github.com/altessa-s/go-atlas/transport/http/server/router/std"

	httpconfig "github.com/altessa-s/go-atlas/config/http"
	factory "github.com/altessa-s/go-atlas/factory/transport/http/server"
)

func TestWriteTimeoutDisabledKeepsSSEStreamOpen(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "http.yaml"), []byte(`writeTimeout: "0s"`), 0o600))
	var cfg httpconfig.Config
	_, err := loader.New(nil, loader.WithPath(dir), loader.WithStrict(), loader.WithSkipEnv()).Load(&cfg)
	require.NoError(t, err)

	rt := std.New()
	rt.HandleFunc("/events", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		controller := http.NewResponseController(w)
		if _, err := io.WriteString(w, "data: started\n\n"); err != nil {
			return
		}
		if err := controller.Flush(); err != nil {
			return
		}

		timer := time.NewTimer(server.DefaultWriteTimeout + 100*time.Millisecond)
		defer timer.Stop()
		select {
		case <-r.Context().Done():
			return
		case <-timer.C:
		}
		_, _ = io.WriteString(w, "data: still open\n\n")
	})

	srv, err := factory.New(&cfg).WithRouter(rt).WithListenAddress("127.0.0.1:0").Build()
	require.NoError(t, err)
	require.NoError(t, srv.Start())
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), 5*time.Second)
		defer cancel()
		require.NoError(t, srv.Shutdown(ctx))
	})

	client := &http.Client{Timeout: server.DefaultWriteTimeout + 10*time.Second}
	defer client.CloseIdleConnections()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+srv.Listener().Addr().String()+"/events", nil)
	require.NoError(t, err)
	resp, err := client.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)
	require.Equal(t, "text/event-stream", resp.Header.Get("Content-Type"))
	stream := bufio.NewReader(resp.Body)
	first, err := stream.ReadString('\n')
	require.NoError(t, err)
	require.Equal(t, "data: started\n", first)
	rest, err := io.ReadAll(stream)
	require.NoError(t, err)
	require.Equal(t, "\ndata: still open\n\n", string(rest))
}
