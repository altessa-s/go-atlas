// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package objectstore

import (
	"net/url"
	"regexp"
	"slices"
	"strings"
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
		{name: "IPv4 bucket", endpoint: "https://s3.example.com", bucket: "192.168.1.1"},
		{name: "zero-padded IPv4 bucket", endpoint: "https://s3.example.com", bucket: "192.168.001.001"},
		{name: "long DNS label", endpoint: "https://s3.example.com", bucket: strings.Repeat("a", 70)},
		{name: "long dotted bucket", endpoint: "https://s3.example.com", bucket: strings.Repeat("a", 33) + "." + strings.Repeat("b", 30)},
		{name: "short bucket", endpoint: "https://s3.example.com", bucket: "ab"},
		{name: "IP endpoint", endpoint: "https://127.0.0.1:9000", bucket: "reports"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			base, err := bucketURL(tc.endpoint, tc.bucket, true)
			if tc.want == "" {
				require.ErrorIs(t, err, ErrInvalidRequest)

				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, objectURL(base, "/nested+key").String())
		})
	}
}

func FuzzObjectURLKey(f *testing.F) {
	f.Add("a//../café +%?:#@")
	f.Add("/start/end/")
	f.Add("nested/café +%?:#@")
	f.Add("\x00")
	f.Add("\xff")
	f.Add("")

	f.Fuzz(func(t *testing.T, key string) {
		base, err := bucketURL("https://s3.example.com", "reports", false)
		require.NoError(t, err)
		client := Client{base: base}
		target, err := client.objectTarget(key)
		if key == "" || len(key) > 1024 || !utf8.ValidString(key) {
			require.ErrorIs(t, err, ErrInvalidRequest)
			return
		}
		// The wire helper preserves the literal key, even when the client
		// rejects ambiguous segments before constructing an HTTP request.
		u := objectURL(base, key)
		segments := strings.Split(key, "/")
		if slices.Contains(segments, "") || slices.Contains(segments, ".") || slices.Contains(segments, "..") {
			require.ErrorIs(t, err, ErrInvalidRequest)
		} else {
			require.NoError(t, err)
			assert.Equal(t, u, target)
		}

		roundTrip, err := url.Parse(u.String())
		require.NoError(t, err)
		assert.Equal(t, "/reports/"+key, roundTrip.Path)
		assert.Equal(t, "s3.example.com", roundTrip.Host)
		assert.Empty(t, roundTrip.RawQuery)
		assert.Empty(t, roundTrip.Fragment)
	})
}

func FuzzBucketURL(f *testing.F) {
	for _, bucket := range []string{
		"daily.reports", "abc", "ab", strings.Repeat("a", 63), strings.Repeat("a", 70),
		strings.Repeat("a", 33) + "." + strings.Repeat("b", 30),
		"192.168.1.1", "192.168.001.001", "bucket.", "a..b", "a.-b", "a-.b",
		"a/b", `a\b`, "a\x08", "%2e%2e%2fother", "a?b", "a#b",
	} {
		f.Add(bucket)
	}
	label := regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)
	octet := regexp.MustCompile(`^[0-9]{1,3}$`)
	pathName := regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]*$`)
	const endpoint = "https://s3.example.com:9443/gateway"

	f.Fuzz(func(t *testing.T, bucket string) {
		target, err := bucketURL(endpoint, bucket, false)
		if pathName.MatchString(bucket) {
			require.NoError(t, err)
			assert.Equal(t, endpoint+"/"+bucket, target.String())
		} else {
			require.ErrorIs(t, err, ErrInvalidRequest)
		}

		labels := strings.Split(bucket, ".")
		ipLike := len(labels) == 4
		valid := len(bucket) >= 3 && len(bucket) <= 63
		for _, part := range labels {
			ipLike = ipLike && octet.MatchString(part)
			valid = valid && label.MatchString(part)
		}
		target, err = bucketURL(endpoint, bucket, true)
		if !valid || ipLike {
			require.ErrorIs(t, err, ErrInvalidRequest)
			return
		}
		require.NoError(t, err)
		assert.Equal(t, "https://"+bucket+".s3.example.com:9443/gateway", target.String())
	})
}
