// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package validators_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/altessa-s/go-atlas/config/validators"

	validation "github.com/go-ozzo/ozzo-validation/v4"
)

func TestHTTPSURL(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name              string
		url               string
		allowHTTP         bool
		allowLoopbackHTTP bool
		wantErr           bool
	}{
		{name: "optional", url: ""},
		{name: "https", url: "https://api.example:8443/mcp"},
		{name: "localhost", url: "http://LOCALHOST:7893/mcp", allowLoopbackHTTP: true},
		{name: "IPv4 loopback", url: "http://127.0.0.1:7893/mcp", allowLoopbackHTTP: true},
		{name: "IPv6 loopback", url: "http://[::1]:7893/mcp", allowLoopbackHTTP: true},
		{name: "loopback disabled", url: "http://localhost:7893/mcp", wantErr: true},
		{name: "public http", url: "http://api.example/mcp", allowLoopbackHTTP: true, wantErr: true},
		{name: "public http enabled", url: "http://api.example/mcp", allowHTTP: true},
		{name: "other scheme", url: "ftp://localhost/mcp", allowHTTP: true, allowLoopbackHTTP: true, wantErr: true},
		{name: "missing host", url: "https:///mcp", wantErr: true},
		{name: "relative", url: "/mcp", wantErr: true},
		{name: "URL components permitted", url: "https://user@api.example/mcp?x=1#section"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			err := validation.Validate(tc.url, validators.HTTPSURL(tc.allowHTTP, tc.allowLoopbackHTTP))
			if tc.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
		})
	}
}

func TestHTTPSEndpointURL(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name    string
		url     string
		wantErr bool
	}{
		{name: "optional", url: ""},
		{name: "https", url: "https://api.example/mcp"},
		{name: "encoded delimiters in path", url: "https://api.example/%3F%23"},
		{name: "localhost", url: "http://localhost:7893/mcp"},
		{name: "IPv4 loopback", url: "http://127.0.0.1:7893/mcp"},
		{name: "IPv6 loopback", url: "http://[::1]:7893/mcp"},
		{name: "public http", url: "http://api.example/mcp", wantErr: true},
		{name: "missing host", url: "https:///mcp", wantErr: true},
		{name: "port without hostname", url: "https://:7893/mcp", wantErr: true},
		{name: "userinfo", url: "https://user:pass@api.example/mcp", wantErr: true},
		{name: "empty userinfo", url: "https://@api.example/mcp", wantErr: true},
		{name: "query", url: "https://api.example/mcp?x=1", wantErr: true},
		{name: "empty query", url: "https://api.example/mcp?", wantErr: true},
		{name: "fragment", url: "https://api.example/mcp#section", wantErr: true},
		{name: "empty fragment", url: "https://api.example/mcp#", wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			err := validation.Validate(tc.url, validators.HTTPSEndpointURL(false, true))
			if tc.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
		})
	}
}
