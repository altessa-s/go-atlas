// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package factory

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/altessa-s/go-atlas/internal/testhelpers"

	tlsconfig "github.com/altessa-s/go-atlas/config/tls"
	tlsfactory "github.com/altessa-s/go-atlas/factory/ext/tlsutils"
	tlsproviders "github.com/altessa-s/go-tlsutils/providers"
	tlsvault "github.com/altessa-s/go-tlsutils/providers/vault"
	vaultApi "github.com/hashicorp/vault/api"
)

var _ tlsproviders.Provider = (*issuingProvider)(nil)

// issuingProvider stands in for the Vault provider: it records the server names it is asked for and issues
// certificates valid for lifetime, after failing the first failures requests.
type issuingProvider struct {
	mu            sync.Mutex
	asked         []string
	failures      int
	lifetime      time.Duration
	bare          bool
	noCertificate bool
	noCallback    bool
	noConfig      bool
	der           []byte
}

func (p *issuingProvider) Type() tlsproviders.ProviderType { return tlsproviders.ProviderTypeVault }

func (p *issuingProvider) Close(context.Context) error { return nil }

func (p *issuingProvider) GetClientCertificate(*tls.CertificateRequestInfo) (*tls.Certificate, error) {
	return nil, tlsvault.ErrNilHandshakeInfo
}

func (p *issuingProvider) TLSConfig() (*tls.Config, error) {
	if p.noConfig {
		return nil, nil
	}
	if p.noCallback {
		return &tls.Config{}, nil
	}
	return &tls.Config{GetCertificate: func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
		p.mu.Lock()
		defer p.mu.Unlock()

		if hello == nil {
			return nil, tlsvault.ErrNilHandshakeInfo
		}
		p.asked = append(p.asked, hello.ServerName)
		if hello.ServerName == "" {
			return nil, errors.New("missing server name")
		}
		if p.failures > 0 {
			p.failures--
			return nil, errors.New("vault is sealed")
		}

		if p.noCertificate {
			return nil, nil
		}
		if p.der != nil {
			return &tls.Certificate{Certificate: [][]byte{p.der}}, nil
		}
		if p.bare {
			return &tls.Certificate{}, nil
		}
		return &tls.Certificate{Leaf: &x509.Certificate{
			NotAfter: time.Now().Add(p.lifetime),
			DNSNames: append(role(0).SubjectAlternativeNames, "alt.example", hello.ServerName),
		}}, nil
	}}, nil
}

func (p *issuingProvider) names() string {
	p.mu.Lock()
	defer p.mu.Unlock()

	return strings.Join(p.asked, ",")
}

func role(renewBefore time.Duration) *tlsconfig.ProviderVault {
	return &tlsconfig.ProviderVault{
		Role: "api", CommonName: "api.example.svc.cluster.local", RenewBefore: renewBefore,
		SubjectAlternativeNames: []string{"api", "api.example", "api.example.svc", "api.example.svc.cluster.local"},
	}
}

func TestConfiguredNamesStandInTheCommonNameForUnknownNames(t *testing.T) {
	t.Parallel()

	issuer := &issuingProvider{lifetime: time.Hour}
	cfg, err := newConfiguredNames(issuer, role(time.Minute), true, false).TLSConfig()
	require.NoError(t, err)

	for _, name := range []string{"", "api.example", "API.Example.", "evil.example"} {
		_, err := cfg.GetCertificate(&tls.ClientHelloInfo{ServerName: name})
		require.NoError(t, err, name)
	}
	require.Equal(t, "api.example.svc.cluster.local,api.example,api.example,api.example.svc.cluster.local", issuer.names())
}

func TestWarm(t *testing.T) {
	t.Parallel()

	t.Run("every name once, after Vault recovers", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			issuer := &issuingProvider{failures: 2, lifetime: 24 * time.Hour}
			require.NoError(t, newConfiguredNames(issuer, role(8*time.Hour), true, true).Warm(t.Context()))
			require.Equal(t, "api,api,api,api.example,api.example.svc,api.example.svc.cluster.local", issuer.names())
		})
	})

	t.Run("Vault unreachable until the context ends", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
			defer cancel()
			err := newConfiguredNames(&issuingProvider{failures: 1 << 20, lifetime: time.Hour}, role(time.Minute), true, true).Warm(ctx)
			require.ErrorIs(t, err, context.DeadlineExceeded)
			require.ErrorContains(t, err, "vault is sealed")
			require.ErrorContains(t, err, "role api")
		})
	})

	t.Run("backoff stays bounded while Vault is sealed", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			start := time.Now()
			issuer := &issuingProvider{failures: 15, lifetime: time.Hour}
			require.NoError(t, newConfiguredNames(issuer, role(time.Minute), true, true).Warm(t.Context()))
			require.LessOrEqual(t, time.Since(start), 150*time.Second)
		})
	})

	t.Run("zero renewBefore uses the provider default", func(t *testing.T) {
		t.Parallel()

		client, err := vaultApi.NewClient(vaultApi.DefaultConfig())
		require.NoError(t, err)
		provider, err := BuilderWithOptions(client, WithIssueOnBuild())(&tlsconfig.Provider{Vault: role(0)}, tlsfactory.ProviderEnv{})
		require.NoError(t, err)
		p, ok := provider.(*configuredNames)
		require.True(t, ok)
		original := p.vaultProvider
		t.Cleanup(func() { require.NoError(t, original.Close(t.Context())) })
		p.vaultProvider = &issuingProvider{lifetime: 5 * time.Minute}
		err = p.Warm(t.Context())
		require.ErrorContains(t, err, "not longer than renewBefore 10m0s")
	})

	t.Run("nil certificate", func(t *testing.T) {
		t.Parallel()

		err := newConfiguredNames(&issuingProvider{noCertificate: true}, role(time.Minute), true, true).Warm(t.Context())
		require.ErrorContains(t, err, "no TLS certificate")
	})

	t.Run("role TTL within renewBefore", func(t *testing.T) {
		t.Parallel()

		err := newConfiguredNames(&issuingProvider{lifetime: time.Hour}, role(8*time.Hour), true, true).Warm(t.Context())
		require.ErrorContains(t, err, "not longer than renewBefore 8h0m0s")
	})

	t.Run("a certificate without a leaf", func(t *testing.T) {
		t.Parallel()

		err := newConfiguredNames(&issuingProvider{bare: true}, role(time.Minute), true, true).Warm(t.Context())
		require.ErrorContains(t, err, "no TLS certificate of api from Vault role api")
	})

	t.Run("without IssueOnBuild", func(t *testing.T) {
		t.Parallel()

		issuer := &issuingProvider{failures: 1 << 20}
		require.NoError(t, newConfiguredNames(issuer, role(time.Minute), true, false).Warm(t.Context()))
		require.Empty(t, issuer.names())
	})
}

// TestNamesPassThroughWithoutFallback asks Vault for every server name unless the fallback is on.
func TestNamesPassThroughWithoutFallback(t *testing.T) {
	t.Parallel()

	issuer := &issuingProvider{lifetime: time.Hour}
	cfg, err := newConfiguredNames(issuer, role(time.Minute), false, true).TLSConfig()
	require.NoError(t, err)
	_, err = cfg.GetCertificate(&tls.ClientHelloInfo{ServerName: "other.example"})
	require.NoError(t, err)
	require.Equal(t, "other.example", issuer.names())
}

func TestConfiguredNames_NormalizesAndSnapshots(t *testing.T) {
	t.Parallel()

	issuer := &issuingProvider{lifetime: time.Hour}
	role := &tlsconfig.ProviderVault{
		CommonName: " API.Example. ", Role: "api",
		SubjectAlternativeNames: []string{"", " ALT.Example. ", "alt.example"},
	}
	p := newConfiguredNames(issuer, role, true, true)
	role.CommonName = "changed.example"
	cfg, err := p.TLSConfig()
	require.NoError(t, err)
	for _, name := range []string{"", "unknown.example", " ALT.Example. "} {
		_, err := cfg.GetCertificate(&tls.ClientHelloInfo{ServerName: name})
		require.NoError(t, err)
	}
	require.Equal(t, "api.example,api.example,alt.example", issuer.names())
	require.NoError(t, p.Warm(t.Context()))
	require.Equal(t, "api.example,api.example,alt.example,alt.example,api.example", issuer.names())
}

func TestConfiguredNames_NilHello(t *testing.T) {
	t.Parallel()

	cfg, err := newConfiguredNames(&issuingProvider{}, role(time.Minute), true, false).TLSConfig()
	require.NoError(t, err)
	_, err = cfg.GetCertificate(nil)
	require.ErrorIs(t, err, tlsvault.ErrNilHandshakeInfo)
}

func TestWarm_WithoutUsableNames(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		issuer := &issuingProvider{}
		cfg := &tlsconfig.ProviderVault{Role: "api", SubjectAlternativeNames: []string{"", " . "}}
		err := newConfiguredNames(issuer, cfg, true, true).Warm(ctx)
		require.ErrorContains(t, err, "no configured names")
		require.Empty(t, issuer.names())
	})
}

func TestConfiguredNames_MissingCallback(t *testing.T) {
	t.Parallel()

	for _, issuer := range []*issuingProvider{{noConfig: true}, {noCallback: true}} {
		p := newConfiguredNames(issuer, role(time.Minute), true, true)
		cfg, err := p.TLSConfig()
		require.NoError(t, err)
		if cfg != nil {
			require.Nil(t, cfg.GetCertificate)
		}
		require.ErrorContains(t, p.Warm(t.Context()), "no TLS certificate callback")
	}
}

func TestWarm_ParsesDERLeaf(t *testing.T) {
	t.Parallel()

	_, _, cert := testhelpers.SelfSignedCert(t)
	cfg := &tlsconfig.ProviderVault{CommonName: "localhost", Role: "web", RenewBefore: time.Minute}
	require.NoError(t, newConfiguredNames(&issuingProvider{der: cert.Certificate[0]}, cfg, false, true).Warm(t.Context()))
	err := newConfiguredNames(&issuingProvider{der: []byte("invalid")}, cfg, false, true).Warm(t.Context())
	require.ErrorContains(t, err, "parse the TLS certificate")
}
