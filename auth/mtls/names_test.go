// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package mtls_test

import (
	"crypto/x509"
	"crypto/x509/pkix"
	"net"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/altessa-s/go-atlas/audit/decision"
	"github.com/altessa-s/go-atlas/auth/mtls"
	"github.com/altessa-s/go-atlas/auth/principal"

	coreerrs "github.com/altessa-s/go-atlas-core/errors"
)

func TestAllowedNames(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		cert *x509.Certificate
		pins []string
		want string
	}{
		{name: "exact", cert: &x509.Certificate{DNSNames: []string{"web"}}, pins: []string{"web"}, want: "web"},
		{name: "uppercase SAN", cert: &x509.Certificate{DNSNames: []string{"WEB"}}, pins: []string{"web"}, want: "web"},
		{name: "uppercase pin", cert: &x509.Certificate{DNSNames: []string{"web"}}, pins: []string{"WEB"}, want: "web"},
		{name: "multiple SANs", cert: &x509.Certificate{DNSNames: []string{"a", "web"}}, pins: []string{"web"}, want: "web"},
		{name: "pin order", cert: &x509.Certificate{DNSNames: []string{"a", "web"}}, pins: []string{"WEB", "a"}, want: "web"},
		{name: "common name", cert: &x509.Certificate{Subject: pkix.Name{CommonName: "WEB"}}, pins: []string{"web"}, want: "web"},
		{
			name: "DNS SAN overrides common name",
			cert: &x509.Certificate{DNSNames: []string{"other"}, Subject: pkix.Name{CommonName: "web"}},
			pins: []string{"web"},
		},
		{
			name: "wildcard SAN",
			cert: &x509.Certificate{DNSNames: []string{"*.example.org"}, Subject: pkix.Name{CommonName: "web.example.org"}},
			pins: []string{"web.example.org"},
		},
		{name: "Kelvin sign", cert: &x509.Certificate{Subject: pkix.Name{CommonName: "Key"}}, pins: []string{"key"}},
		{name: "long s", cert: &x509.Certificate{Subject: pkix.Name{CommonName: "ſite"}}, pins: []string{"site"}},
		{
			name: "only IP SAN",
			cert: &x509.Certificate{IPAddresses: []net.IP{net.IPv4(192, 0, 2, 1)}, Subject: pkix.Name{CommonName: "web"}},
			pins: []string{"web"}, want: "web",
		},
		{
			name: "only URI SAN",
			cert: &x509.Certificate{URIs: []*url.URL{{Scheme: "spiffe", Host: "web"}}, Subject: pkix.Name{CommonName: "web"}},
			pins: []string{"web"}, want: "web",
		},
		{name: "email SAN is not a name", cert: &x509.Certificate{EmailAddresses: []string{"web@example.org"}}, pins: []string{"example.org"}},
		{name: "empty certificate", cert: &x509.Certificate{}, pins: []string{"web"}},
		{name: "nil certificate", pins: []string{"web"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			validate, identity, err := mtls.AllowedNames(tc.pins...)
			require.NoError(t, err)
			validationErr := validate(t.Context(), tc.cert)
			got, identityErr := identity(tc.cert)
			if tc.want == "" {
				require.ErrorIs(t, validationErr, mtls.ErrNameNotAllowed)
				require.ErrorIs(t, identityErr, mtls.ErrNameNotAllowed)
				require.Nil(t, got)
				return
			}
			require.NoError(t, validationErr)
			require.NoError(t, identityErr)
			require.Equal(t, principal.Principal{Subject: tc.want}, got)
		})
	}
}

func TestAllowedNamesInvalidConfiguration(t *testing.T) {
	t.Parallel()
	label := strings.Repeat("a", 63)
	for _, tc := range []struct {
		name string
		pins []string
	}{
		{name: "empty list"},
		{name: "empty name", pins: []string{""}},
		{name: "oversized name", pins: []string{strings.Repeat(label+".", 3) + label[:62]}},
		{name: "oversized label", pins: []string{label + "a"}},
		{name: "underscore", pins: []string{"a_b"}},
		{name: "leading hyphen", pins: []string{"-web"}},
		{name: "trailing hyphen", pins: []string{"web-"}},
		{name: "trailing dot", pins: []string{"web."}},
		{name: "empty label", pins: []string{"web..org"}},
		{name: "non ASCII", pins: []string{"éxample.org"}},
		{name: "wildcard", pins: []string{"*.example.org"}},
		{name: "case duplicate", pins: []string{"web", "WEB"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			validate, identity, err := mtls.AllowedNames(tc.pins...)
			require.ErrorIs(t, err, coreerrs.ErrInvalidArgument)
			require.Nil(t, validate)
			require.Nil(t, identity)
		})
	}
	_, _, err := mtls.AllowedNames(label, strings.Repeat(label+".", 3)+label[:61], "web-2")
	require.NoError(t, err)
}

func TestAllowedNamesAudit(t *testing.T) {
	t.Parallel()
	pins := []string{"WEB"}
	validate, identity, err := mtls.AllowedNames(pins...)
	require.NoError(t, err)
	pins[0] = "other"
	sink := &captureSink{}
	auth := newAuthenticator(t,
		mtls.WithInsecureAnyTrustDomain(),
		mtls.WithValidator(validate),
		mtls.WithIdentity(identity),
		mtls.WithAudit(decision.NewRecorder(sink, decision.WithPolicyMode(decision.PolicyAll)), func(data any) string {
			return data.(principal.Principal).Subject
		}),
	)
	_, err = auth.Authenticate(t.Context(), &x509.Certificate{DNSNames: []string{"other"}})
	require.ErrorIs(t, err, mtls.ErrNameNotAllowed)
	got, err := auth.Authenticate(t.Context(), &x509.Certificate{DNSNames: []string{"WEB"}})
	require.NoError(t, err)
	require.Equal(t, principal.Principal{Subject: "web"}, got)
	require.Len(t, sink.got, 2)
	require.False(t, sink.got[0].Allowed)
	require.Equal(t, "name_not_allowed", sink.got[0].Reason)
	require.True(t, sink.got[1].Allowed)
	require.Equal(t, "web", sink.got[1].Subject)
}

func TestStrictEKUValidator(t *testing.T) {
	t.Parallel()
	const client, server, anyUsage = x509.ExtKeyUsageClientAuth, x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageAny
	for _, tc := range []struct {
		name     string
		usages   []x509.ExtKeyUsage
		required []x509.ExtKeyUsage
		wantErr  error
	}{
		{name: "client", usages: []x509.ExtKeyUsage{client}, required: []x509.ExtKeyUsage{client}},
		{name: "multiple usages", usages: []x509.ExtKeyUsage{client, server}, required: []x509.ExtKeyUsage{client}},
		{name: "multiple requirements", usages: []x509.ExtKeyUsage{client, server}, required: []x509.ExtKeyUsage{client, server}},
		{name: "partially satisfied", usages: []x509.ExtKeyUsage{client, anyUsage}, required: []x509.ExtKeyUsage{client, server}, wantErr: mtls.ErrEKUMissing},
		{name: "server only", usages: []x509.ExtKeyUsage{server}, required: []x509.ExtKeyUsage{client}, wantErr: mtls.ErrEKUMissing},
		{name: "any only", usages: []x509.ExtKeyUsage{anyUsage}, required: []x509.ExtKeyUsage{client}, wantErr: mtls.ErrEKUMissing},
		{name: "any required", usages: []x509.ExtKeyUsage{anyUsage}, required: []x509.ExtKeyUsage{anyUsage}, wantErr: mtls.ErrEKUMissing},
		{name: "any among requirements", usages: []x509.ExtKeyUsage{client, anyUsage}, required: []x509.ExtKeyUsage{client, anyUsage}, wantErr: mtls.ErrEKUMissing},
		{name: "missing extension", required: []x509.ExtKeyUsage{client}, wantErr: mtls.ErrEKUMissing},
		{name: "no requirements"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			check := mtls.StrictEKUValidator(tc.required...)
			require.ErrorIs(t, check(t.Context(), &x509.Certificate{ExtKeyUsage: tc.usages}), tc.wantErr)
		})
	}
}
