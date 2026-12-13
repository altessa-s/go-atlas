// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package factory

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/altessa-s/go-atlas-core/retry"

	tlsconfig "github.com/altessa-s/go-atlas/config/tls"
	tlsfactory "github.com/altessa-s/go-atlas/factory/ext/tlsutils"
	tlsproviders "github.com/altessa-s/go-tlsutils/providers"
)

var (
	_ tlsproviders.Provider          = (*configuredNames)(nil)
	_ tlsproviders.ClientCertificate = (*configuredNames)(nil)
	_ tlsfactory.Warmer              = (*configuredNames)(nil)
)

const (
	issueRetryDelay    = time.Second
	issueRetryMaxDelay = 10 * time.Second
	issueRetryJitter   = 0.2
)

type vaultProvider interface {
	tlsproviders.Provider
	tlsproviders.ClientCertificate
}

// configuredNames wraps the Vault provider. With fallback set, a ClientHello without a server name (a probe, or any
// client dialing a Pod IP) or with a name the role cannot issue gets the certificate of the common name, so no
// handshake asks Vault for a name it refuses. With issueOnBuild set, Warm obtains the certificates of the names.
type configuredNames struct {
	vaultProvider

	commonName   string
	role         string
	renewBefore  time.Duration
	names        []string
	ipNames      []string
	uriNames     []string
	fallback     bool
	issueOnBuild bool
}

func newConfiguredNames(p vaultProvider, cfg *tlsconfig.ProviderVault, fallback, issueOnBuild bool) *configuredNames {
	names := normalizeNames(slices.Concat([]string{cfg.CommonName}, cfg.SubjectAlternativeNames))
	slices.Sort(names)

	return &configuredNames{
		vaultProvider: p,
		commonName:    normalizeName(cfg.CommonName),
		role:          strings.TrimSpace(cfg.Role),
		renewBefore:   cfg.RenewBefore,
		names:         slices.Compact(names),
		ipNames:       slices.Clone(cfg.IPSubjectAlternativeNames),
		uriNames:      slices.Clone(cfg.URISubjectAlternativeNames),
		fallback:      fallback,
		issueOnBuild:  issueOnBuild,
	}
}

func normalizeName(name string) string {
	return strings.TrimRight(strings.ToLower(strings.TrimSpace(name)), ".")
}

func normalizeNames(names []string) []string {
	normalized := make([]string, 0, len(names))
	for _, name := range names {
		if name = normalizeName(name); name != "" {
			normalized = append(normalized, name)
		}
	}
	return normalized
}

// TLSConfig returns the server configuration of the provider with the common name standing in for a missing or
// unknown server name.
func (p *configuredNames) TLSConfig() (*tls.Config, error) {
	cfg, err := p.vaultProvider.TLSConfig()
	if err != nil || !p.fallback || cfg == nil || cfg.GetCertificate == nil {
		return cfg, err
	}

	certificate := cfg.GetCertificate
	cfg.GetCertificate = func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
		if hello == nil {
			return certificate(nil)
		}

		name := normalizeName(hello.ServerName)
		if !slices.Contains(p.names, name) {
			name = p.commonName
		}
		named := *hello
		named.ServerName = name
		return certificate(&named)
	}

	return cfg, nil
}

// Warm obtains the certificate of every configured name when the builder asked for it with [WithIssueOnBuild].
// It retries issuance until ctx ends and rejects certificates that expire within renewBefore or lack a configured identity.
func (p *configuredNames) Warm(ctx context.Context) error {
	if !p.issueOnBuild {
		return nil
	}
	if len(p.names) == 0 {
		return fmt.Errorf("no configured names for Vault role %s", p.role)
	}

	cfg, err := p.vaultProvider.TLSConfig()
	if err != nil {
		return fmt.Errorf("build the Vault TLS configuration: %w", err)
	}
	if cfg == nil || cfg.GetCertificate == nil {
		return fmt.Errorf("no TLS certificate callback for Vault role %s", p.role)
	}

	policy := retry.NewPolicy(
		retry.WithMaxAttempts(-1),
		retry.WithNextDelay(retry.Exponential(issueRetryDelay, retry.WithExponentialMaxDelay(issueRetryMaxDelay),
			retry.WithExponentialJitter(issueRetryJitter), retry.WithExponentialJitterMode(retry.JitterSymmetric))),
		retry.WithJoinLastError(),
	)
	for _, name := range p.names {
		var certificate *tls.Certificate
		var lastErr error
		err := policy.Do(ctx, func(attemptCtx context.Context) error {
			var issueErr error
			certificate, issueErr = getCertificate(attemptCtx, name, cfg.GetCertificate)
			// Keep the preceding Vault failure if this attempt ended with the build context.
			if attemptCtx.Err() != nil && errors.Is(issueErr, attemptCtx.Err()) && lastErr != nil {
				return errors.Join(lastErr, issueErr)
			}
			lastErr = issueErr
			return issueErr
		})
		if err != nil {
			return fmt.Errorf("obtain the TLS certificate of %s from Vault role %s: %w", name, p.role, err)
		}
		if err := p.validateCertificate(name, certificate); err != nil {
			return err
		}
	}

	return nil
}

// getCertificate uses an in-memory ClientHello to pass ctx through the Vault
// provider's TLS callback and populate the same cache as a live handshake.
func getCertificate(ctx context.Context, name string, get func(*tls.ClientHelloInfo) (*tls.Certificate, error)) (*tls.Certificate, error) {
	server, client := net.Pipe()
	defer func() { _ = server.Close() }()
	clientDone := make(chan struct{})
	go func() {
		defer close(clientDone)
		defer func() { _ = client.Close() }()
		_ = tls.Client(client, &tls.Config{ServerName: name}).HandshakeContext(ctx)
	}()
	defer func() {
		_ = client.Close()
		<-clientDone
	}()

	var cert *tls.Certificate
	var issueErr error
	stop := errors.New("certificate callback completed")
	err := tls.Server(server, &tls.Config{GetConfigForClient: func(hello *tls.ClientHelloInfo) (*tls.Config, error) {
		// TLS omits IP literals from SNI. Use the exact configured cache key.
		hello.ServerName = name
		cert, issueErr = get(hello)
		// Stop after the callback, before negotiating TLS or verifying trust.
		return nil, stop
	}}).HandshakeContext(ctx)
	if ctx.Err() != nil {
		return nil, errors.Join(issueErr, ctx.Err())
	}
	if !errors.Is(err, stop) {
		return nil, err
	}
	return cert, issueErr
}

func (p *configuredNames) validateCertificate(name string, certificate *tls.Certificate) error {
	if certificate == nil {
		return fmt.Errorf("no TLS certificate of %s from Vault role %s", name, p.role)
	}
	leaf := certificate.Leaf
	if leaf == nil && len(certificate.Certificate) > 0 {
		var err error
		if leaf, err = x509.ParseCertificate(certificate.Certificate[0]); err != nil {
			return fmt.Errorf("parse the TLS certificate of %s from Vault role %s: %w", name, p.role, err)
		}
	}
	if leaf == nil {
		return fmt.Errorf("no TLS certificate of %s from Vault role %s", name, p.role)
	}
	if valid := time.Until(leaf.NotAfter); valid <= p.renewBefore {
		return fmt.Errorf("the certificate of %s from Vault role %s is valid for %s, not longer than renewBefore %s",
			name, p.role, valid.Round(time.Second), p.renewBefore)
	}
	for _, identity := range slices.Concat(p.names, p.ipNames) {
		if err := leaf.VerifyHostname(identity); err != nil {
			return fmt.Errorf("the certificate of %s from Vault role %s does not cover %q: %w", name, p.role, identity, err)
		}
	}
	for _, identity := range p.uriNames {
		if !slices.ContainsFunc(leaf.URIs, func(u *url.URL) bool { return u.String() == strings.TrimSpace(identity) }) {
			return fmt.Errorf("the certificate of %s from Vault role %s does not carry the URI %q", name, p.role, identity)
		}
	}
	return nil
}
