// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package s3probe

import (
	"net/url"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestVirtualHostedObjectURL(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name, endpoint, bucket, want string
	}{
		{
			name: "bucket in hostname", endpoint: "https://s3.example.com:9443/base/?discard#fragment",
			bucket: "daily.reports", want: "https://daily.reports.s3.example.com:9443/base//nested%2Bkey",
		},
		{name: "invalid DNS label", endpoint: "https://s3.example.com", bucket: "daily_reports"},
		{name: "IP endpoint", endpoint: "https://127.0.0.1:9000", bucket: "reports"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			u, err := objectURL(PutObjectRequest{
				Request: Request{Endpoint: tc.endpoint, Bucket: tc.bucket, AccessKey: "test", SecretKey: "test"},
				Key:     "/nested+key", VirtualHosted: true,
			})
			if tc.want == "" {
				require.ErrorIs(t, err, ErrInvalidRequest)

				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, u.String())
		})
	}
}

func FuzzObjectURLKey(f *testing.F) {
	f.Add("a//../café +%?:#@")
	f.Add("/start/end/")
	f.Add("\x00")
	f.Add("\xff")
	f.Add("")

	f.Fuzz(func(t *testing.T, key string) {
		req := PutObjectRequest{
			Request: Request{Endpoint: "https://s3.example.com", Bucket: "reports", AccessKey: "test", SecretKey: "test"},
			Key:     key,
		}
		u, err := objectURL(req)
		if key == "" || len(key) > 1024 || !utf8.ValidString(key) {
			require.ErrorIs(t, err, ErrInvalidRequest)

			return
		}
		require.NoError(t, err)
		roundTrip, err := url.Parse(u.String())
		require.NoError(t, err)
		assert.Equal(t, "/reports/"+key, roundTrip.Path)
		assert.Equal(t, "s3.example.com", roundTrip.Host)
		assert.Empty(t, roundTrip.RawQuery)
		assert.Empty(t, roundTrip.Fragment)
	})
}
