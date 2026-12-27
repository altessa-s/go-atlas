// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package httpconfig_test

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/altessa-s/go-nomos/loader"

	httpconfig "github.com/altessa-s/go-atlas/config/http"
)

func TestLoadWriteTimeout(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		yaml string
		want *time.Duration
	}{
		{name: "omitted", yaml: "{}"},
		{name: "disabled", yaml: `writeTimeout: "0s"`, want: new(time.Duration(0))},
		{name: "positive", yaml: `writeTimeout: "5s"`, want: new(5 * time.Second)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()
			require.NoError(t, os.WriteFile(filepath.Join(dir, "http.yaml"), []byte(tc.yaml), 0o600))
			var cfg httpconfig.Config
			_, err := loader.New(nil, loader.WithPath(dir), loader.WithStrict(), loader.WithSkipEnv()).Load(&cfg)
			require.NoError(t, err)
			require.NoError(t, cfg.Validate())
			require.Equal(t, tc.want, cfg.WriteTimeout)
		})
	}
}

func TestLoadListenAddress(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		yaml string
		want string
	}{
		{name: "omitted", yaml: "{}", want: "127.0.0.1:9080"},
		{name: "explicit wildcard", yaml: "listenAddress: 0.0.0.0:9080", want: "0.0.0.0:9080"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()
			require.NoError(t, os.WriteFile(filepath.Join(dir, "http.yaml"), []byte(tc.yaml), 0o600))
			var cfg httpconfig.Config
			_, err := loader.New(nil, loader.WithPath(dir), loader.WithStrict(), loader.WithSkipEnv()).Load(&cfg)
			require.NoError(t, err)
			require.Equal(t, tc.want, cfg.ListenAddress)
		})
	}
}
