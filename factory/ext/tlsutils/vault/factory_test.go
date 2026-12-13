// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package factory_test

import (
	"context"
	"crypto/tls"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/altessa-s/go-atlas/factory/ext/tlsutils/vault"
	"github.com/altessa-s/go-atlas/internal/testhelpers"

	tlsconfig "github.com/altessa-s/go-atlas/config/tls"
	tlsfactory "github.com/altessa-s/go-atlas/factory/ext/tlsutils"
	tlsproviders "github.com/altessa-s/go-tlsutils/providers"
	tlsvault "github.com/altessa-s/go-tlsutils/providers/vault"
	vaultApi "github.com/hashicorp/vault/api"
)

func TestBuilder(t *testing.T) {
	t.Parallel()
	vc, err := vaultApi.NewClient(vaultApi.DefaultConfig())
	require.NoError(t, err)

	cfg := &tlsconfig.Provider{Vault: &tlsconfig.ProviderVault{
		CommonName: "svc.example.com", Role: "web",
		SubjectAlternativeNames:   []string{"alt.example.com"},
		IPSubjectAlternativeNames: []string{"10.0.0.1"},
	}}
	p, err := factory.Builder(vc)(cfg, tlsfactory.ProviderEnv{Logger: slog.New(slog.DiscardHandler), CacheDir: t.TempDir()})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, p.Close(t.Context())) })
	require.Equal(t, tlsproviders.ProviderTypeVault, p.Type())
	require.IsType(t, &tlsvault.Vault{}, p)
}

func TestBuilder_RequiresClient(t *testing.T) {
	t.Parallel()

	_, err := tlsfactory.New(&tlsconfig.Provider{Vault: &tlsconfig.ProviderVault{CommonName: "x", Role: "r"}}).
		UseProvider(tlsproviders.ProviderTypeVault, factory.Builder(nil)).
		Build(t.Context())
	require.ErrorIs(t, err, factory.ErrClientRequired)
}

func TestBuilder_ConcurrentIssuanceWithDuplicateNormalizedSANs(t *testing.T) {
	t.Parallel()

	errVault := errors.New("test Vault response")
	config := vaultApi.DefaultConfig()
	config.Address = "http://vault.test"
	config.MaxRetries = 0
	config.HttpClient = &http.Client{Transport: vaultTransport(func(*http.Request) (*http.Response, error) {
		return nil, errVault
	})}
	vc, err := vaultApi.NewClient(config)
	require.NoError(t, err)
	cfg := &tlsconfig.Provider{Vault: &tlsconfig.ProviderVault{
		CommonName: "svc.example", Role: "web",
		SubjectAlternativeNames: []string{"alt.example", "ALT.Example."},
	}}
	p, err := factory.BuilderWithOptions(vc, factory.WithConfiguredNames())(cfg, tlsfactory.ProviderEnv{})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, p.Close(t.Context())) })
	server, err := p.TLSConfig()
	require.NoError(t, err)

	// Different names bypass certify's per-name request coalescing.
	var requests sync.WaitGroup
	start := make(chan struct{})
	for _, name := range []string{"svc.example", "alt.example"} {
		requests.Go(func() {
			<-start
			if _, err := server.GetCertificate(&tls.ClientHelloInfo{ServerName: name}); !errors.Is(err, errVault) {
				t.Errorf("GetCertificate(%q) = %v, want %v", name, err, errVault)
			}
		})
	}
	close(start)
	requests.Wait()
}

func TestBuild_CancelsVaultRequest(t *testing.T) {
	t.Parallel()

	started, canceled, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
	config := vaultApi.DefaultConfig()
	config.Address = "http://vault.test"
	config.MaxRetries = 0
	config.HttpClient = &http.Client{Transport: vaultTransport(func(r *http.Request) (*http.Response, error) {
		close(started)
		select {
		case <-r.Context().Done():
			close(canceled)
			return nil, r.Context().Err()
		case <-release:
			return nil, context.Canceled
		}
	})}
	defer close(release)
	vc, err := vaultApi.NewClient(config)
	require.NoError(t, err)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	cfg := &tlsconfig.Provider{Vault: &tlsconfig.ProviderVault{CommonName: "localhost", Role: "web"}}
	built := make(chan error, 1)
	go func() {
		_, err := tlsfactory.New(cfg).UseProvider(tlsproviders.ProviderTypeVault, factory.BuilderWithOptions(vc, factory.WithIssueOnBuild())).Build(ctx)
		built <- err
	}()

	select {
	case <-started:
	case err := <-built:
		t.Fatalf("Build returned before the Vault request: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("Vault did not receive a request")
	}
	cancel()
	select {
	case <-canceled:
	case <-time.After(5 * time.Second):
		t.Fatal("Build cancellation did not cancel the in-flight Vault request")
	}
	select {
	case err := <-built:
		require.ErrorIs(t, err, context.Canceled)
	case <-time.After(5 * time.Second):
		t.Fatal("Build did not return after cancellation")
	}
}

func TestBuild_DeadlineDuringVaultRetry(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		errSealed := errors.New("vault is sealed")
		requests := 0
		config := vaultApi.DefaultConfig()
		config.Address = "http://vault.test"
		config.MaxRetries = 0
		config.HttpClient = &http.Client{Transport: vaultTransport(func(r *http.Request) (*http.Response, error) {
			requests++
			if requests == 1 {
				return nil, errSealed
			}
			<-r.Context().Done()
			return nil, r.Context().Err()
		})}
		vc, err := vaultApi.NewClient(config)
		require.NoError(t, err)
		cfg := &tlsconfig.Provider{Vault: &tlsconfig.ProviderVault{CommonName: "localhost", Role: "web"}}
		start := time.Now()
		deadline := 2 * time.Second
		ctx, cancel := context.WithTimeout(t.Context(), deadline)
		defer cancel()
		_, err = tlsfactory.New(cfg).
			UseProvider(tlsproviders.ProviderTypeVault, factory.BuilderWithOptions(vc, factory.WithIssueOnBuild())).
			Build(ctx)
		require.ErrorIs(t, err, context.DeadlineExceeded)
		require.ErrorIs(t, err, errSealed)
		synctest.Wait()
		require.Equal(t, deadline, time.Since(start))
		require.Equal(t, 2, requests)
	})
}

func TestBuild_RejectsCachedCertificateMissingSAN(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name     string
		dnsNames []string
		ipNames  []string
		uriNames []string
		missing  string
		message  string
	}{
		{name: "DNS", dnsNames: []string{"new.vault.test"}, missing: "new.vault.test", message: "does not cover"},
		{name: "IP", ipNames: []string{"10.0.0.1"}, missing: "10.0.0.1", message: "does not cover"},
		{name: "URI", uriNames: []string{"spiffe://vault.test/ns/web/sa/web"}, missing: "spiffe://vault.test/ns/web/sa/web",
			message: "does not carry the URI"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			cacheDir := seedVaultCache(t)
			vc, err := vaultApi.NewClient(vaultApi.DefaultConfig())
			require.NoError(t, err)
			cfg := &tlsconfig.Provider{Vault: &tlsconfig.ProviderVault{
				CommonName: "localhost", Role: "web", SubjectAlternativeNames: tc.dnsNames, IPSubjectAlternativeNames: tc.ipNames,
				URISubjectAlternativeNames: tc.uriNames,
			}}
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			providers, err := tlsfactory.New(cfg).UseCacheDir(cacheDir).
				UseProvider(tlsproviders.ProviderTypeVault, factory.BuilderWithOptions(vc, factory.WithConfiguredNames(), factory.WithIssueOnBuild())).
				Build(ctx)
			if providers != nil {
				providers.Close(t.Context(), nil)
			}
			require.ErrorContains(t, err, tc.message)
			require.ErrorContains(t, err, tc.missing)
			require.Nil(t, providers)
		})
	}
}

type vaultTransport func(*http.Request) (*http.Response, error)

func (f vaultTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestBuilder_Options(t *testing.T) {
	t.Parallel()

	errVault := errors.New("unexpected Vault request")
	for _, tc := range []struct {
		name     string
		options  []factory.Option
		fallback bool
		warm     bool
	}{
		{name: "configured names", options: []factory.Option{factory.WithConfiguredNames()}, fallback: true},
		{name: "issue on build", options: []factory.Option{factory.WithIssueOnBuild()}, warm: true},
		{name: "both", options: []factory.Option{factory.WithConfiguredNames(), factory.WithIssueOnBuild()}, fallback: true, warm: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			config := vaultApi.DefaultConfig()
			config.Address = "http://vault.test"
			config.MaxRetries = 0
			config.HttpClient = &http.Client{Transport: vaultTransport(func(*http.Request) (*http.Response, error) {
				return nil, errVault
			})}
			vc, err := vaultApi.NewClient(config)
			require.NoError(t, err)
			cfg := &tlsconfig.Provider{Vault: &tlsconfig.ProviderVault{CommonName: "localhost", Role: "web"}}
			p, err := factory.BuilderWithOptions(vc, tc.options...)(cfg, tlsfactory.ProviderEnv{CacheDir: seedVaultCache(t)})
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, p.Close(t.Context())) })

			warmer, ok := p.(tlsfactory.Warmer)
			require.True(t, ok)
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			if tc.warm {
				require.ErrorIs(t, warmer.Warm(ctx), context.Canceled)
				liveCtx, cancel := context.WithTimeout(t.Context(), time.Second)
				defer cancel()
				require.NoError(t, warmer.Warm(liveCtx))
			} else {
				require.NoError(t, warmer.Warm(ctx))
			}

			server, err := p.TLSConfig()
			require.NoError(t, err)
			cert, err := server.GetCertificate(&tls.ClientHelloInfo{ServerName: "unknown.example"})
			if tc.fallback {
				require.NoError(t, err)
				require.NoError(t, cert.Leaf.VerifyHostname("localhost"))
			} else {
				require.ErrorIs(t, err, errVault)
			}

			client, ok := p.(tlsproviders.ClientCertificate)
			require.True(t, ok)
			cert, err = client.GetClientCertificate(&tls.CertificateRequestInfo{})
			require.NoError(t, err)
			require.NoError(t, cert.Leaf.VerifyHostname("localhost"))
			_, err = client.GetClientCertificate(nil)
			require.ErrorIs(t, err, tlsvault.ErrNilHandshakeInfo)
		})
	}
}

func seedVaultCache(t *testing.T) string {
	t.Helper()
	cacheDir := t.TempDir()
	certPEM, keyPEM, _ := testhelpers.SelfSignedCert(t)
	vaultDir := filepath.Join(cacheDir, "vault")
	require.NoError(t, os.Mkdir(vaultDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(vaultDir, "localhost.crt"), certPEM, 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(vaultDir, "localhost.key"), keyPEM, 0o600))
	return cacheDir
}

var _ func(*vaultApi.Client) tlsfactory.ProviderBuilder = factory.Builder
