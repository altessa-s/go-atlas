// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package authconfig_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	authconfig "github.com/altessa-s/go-atlas/config/auth"
)

func callerPolicy() *authconfig.MTLS {
	return &authconfig.MTLS{
		TrustDomains:     []string{"example.org"},
		AllowedIssuerCNs: []string{"Issuing CA"},
		RequiredEKUs:     []string{"clientAuth"},
		CheckExpiry:      true,
	}
}

func TestValidateCallers(t *testing.T) {
	t.Parallel()

	billing := authconfig.Caller{Name: "billing", SpiffeID: "spiffe://example.org/ns/apps/sa/billing"}
	tests := []struct {
		name    string
		policy  func(*authconfig.MTLS) *authconfig.MTLS
		callers []authconfig.Caller
		want    string
	}{
		{name: "valid", callers: []authconfig.Caller{billing, {Name: "audit", SpiffeID: "spiffe://example.org/ns/apps/sa/audit"}}},
		{name: "no policy", policy: func(*authconfig.MTLS) *authconfig.MTLS { return nil }, want: "configure mtls"},
		{name: "any trust domain", policy: func(m *authconfig.MTLS) *authconfig.MTLS { m.AllowAnyTrustDomain = true; return m }, want: "pin trustDomains"},
		{name: "no trust domain", policy: func(m *authconfig.MTLS) *authconfig.MTLS { m.TrustDomains = nil; return m }, want: "pin trustDomains"},
		{name: "no issuer pin", policy: func(m *authconfig.MTLS) *authconfig.MTLS { m.AllowedIssuerCNs = nil; return m }, want: "pin the issuing CA"},
		{name: "issuer key pin", policy: func(m *authconfig.MTLS) *authconfig.MTLS {
			m.AllowedIssuerCNs, m.IssuerKeyIDs = nil, []string{"ab01"}
			return m
		}, callers: []authconfig.Caller{billing}},
		{name: "no clientAuth", policy: func(m *authconfig.MTLS) *authconfig.MTLS { m.RequiredEKUs = []string{"serverAuth"}; return m }, want: "clientAuth"},
		{name: "no expiry check", policy: func(m *authconfig.MTLS) *authconfig.MTLS { m.CheckExpiry = false; return m }, want: "checkExpiry"},
		{name: "invalid SPIFFE ID", callers: []authconfig.Caller{{Name: "billing", SpiffeID: "https://example.org/billing"}}, want: "callers[0].spiffeID"},
		{name: "foreign trust domain", callers: []authconfig.Caller{{Name: "billing", SpiffeID: "spiffe://example.com/ns/apps/sa/billing"}},
			want: `trust domain "example.com" is not in mtls.trustDomains`},
		{name: "repeated name", callers: []authconfig.Caller{billing, {Name: "billing", SpiffeID: "spiffe://example.org/ns/apps/sa/other"}},
			want: "callers[1]: caller \"billing\""},
		{name: "repeated SPIFFE ID", callers: []authconfig.Caller{billing, {Name: "other", SpiffeID: billing.SpiffeID}}, want: "configured twice"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			policy := callerPolicy()
			if tc.policy != nil {
				policy = tc.policy(policy)
			}
			err := authconfig.ValidateCallers(policy, tc.callers)
			if tc.want == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, tc.want)
		})
	}
}

func TestCallerValidate(t *testing.T) {
	t.Parallel()

	require.NoError(t, authconfig.Caller{Name: "billing", SpiffeID: "spiffe://example.org/billing", Scopes: []string{"invoices:read"}}.Validate())
	require.Error(t, authconfig.Caller{SpiffeID: "spiffe://example.org/billing"}.Validate())
	require.Error(t, authconfig.Caller{Name: "billing"}.Validate())
	require.Error(t, authconfig.Caller{Name: "billing", SpiffeID: "spiffe://example.org/billing", Scopes: []string{""}}.Validate())
}
