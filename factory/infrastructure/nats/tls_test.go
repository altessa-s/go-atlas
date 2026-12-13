// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package factory

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/stretchr/testify/require"

	"github.com/altessa-s/go-atlas/internal/testhelpers"

	natsconfig "github.com/altessa-s/go-atlas/config/nats"
	tlsconfig "github.com/altessa-s/go-atlas/config/tls"
)

// billingID is the SPIFFE ID the test server maps to its only user.
const billingID = "spiffe://example.org/ns/default/sa/billing"

// certificateSource hands out one certificate, as a renewing provider would.
type certificateSource struct{ cert tls.Certificate }

func (s *certificateSource) GetClientCertificate(*tls.CertificateRequestInfo) (*tls.Certificate, error) {
	return &s.cert, nil
}

// startMappingServer starts a NATS server that requires a client certificate from ca and names the client by its
// SPIFFE ID (verify_and_map), with a single user for billingID.
func startMappingServer(t *testing.T, ca *testhelpers.CA) *server.Server {
	t.Helper()
	serverCert := ca.SignLeaf(t, testhelpers.WithIPAddresses(net.ParseIP("127.0.0.1")),
		testhelpers.WithExtKeyUsage(x509.ExtKeyUsageServerAuth))
	ns, err := server.NewServer(&server.Options{
		Host:      "127.0.0.1",
		Port:      -1,
		NoLog:     true,
		NoSigs:    true,
		TLS:       true,
		TLSVerify: true,
		TLSMap:    true,
		TLSConfig: &tls.Config{
			MinVersion:   tls.VersionTLS12,
			Certificates: []tls.Certificate{serverCert},
			ClientCAs:    ca.Pool,
			ClientAuth:   tls.RequireAndVerifyClientCert,
		},
		TLSTimeout: 2,
		Users:      []*server.User{{Username: billingID}},
	})
	require.NoError(t, err)
	go ns.Start()
	t.Cleanup(ns.Shutdown)
	require.True(t, ns.ReadyForConnections(5*time.Second))
	return ns
}

// clientLeaf is a client certificate of ca carrying uri as its only URI SAN.
func clientLeaf(t *testing.T, ca *testhelpers.CA, uri string) tls.Certificate {
	t.Helper()
	id, err := url.Parse(uri)
	require.NoError(t, err)
	return ca.SignLeaf(t, testhelpers.WithURIs(id), testhelpers.WithExtKeyUsage(x509.ExtKeyUsageClientAuth))
}

func writePEM(t *testing.T, name, blockType string, der []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	require.NoError(t, os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: blockType, Bytes: der}), 0o600))
	return path
}

func tlsTestConfig(t *testing.T, ns *server.Server, ca *testhelpers.CA, client *tlsconfig.Client) *natsconfig.Config {
	t.Helper()
	client.CACerts = []string{writePEM(t, "ca.crt", "CERTIFICATE", ca.Cert.Raw)}
	client.SkipVerifyMode = tlsconfig.SkipVerifyModeEnforce
	return &natsconfig.Config{
		Hosts:          []string{ns.ClientURL()},
		TLS:            client,
		ConnectTimeout: time.Second,
		ReconnectWait:  10 * time.Millisecond,
		MaxPingsOut:    3,
		PingInterval:   time.Second,
	}
}

func TestBuild_PresentsClientCertificate(t *testing.T) {
	t.Parallel()
	ca := testhelpers.NewCA(t)
	ns := startMappingServer(t, ca)

	conn, err := New(tlsTestConfig(t, ns, ca, &tlsconfig.Client{})).
		UseClientCertificate(&certificateSource{cert: clientLeaf(t, ca, billingID)}).Build()
	require.NoError(t, err)
	t.Cleanup(conn.Close)

	require.Eventually(t, conn.IsConnected, 5*time.Second, 10*time.Millisecond)
	require.True(t, conn.TLSRequired())
	state, err := conn.TLSConnectionState()
	require.NoError(t, err)
	require.Len(t, state.PeerCertificates, 1)
}

func TestBuild_CertificateFilesWinOverSource(t *testing.T) {
	t.Parallel()
	ca := testhelpers.NewCA(t)
	ns := startMappingServer(t, ca)

	leaf := clientLeaf(t, ca, billingID)
	key, err := x509.MarshalPKCS8PrivateKey(leaf.PrivateKey)
	require.NoError(t, err)
	cfg := tlsTestConfig(t, ns, ca, &tlsconfig.Client{
		Certificate: writePEM(t, "tls.crt", "CERTIFICATE", leaf.Certificate[0]),
		PrivateKey:  writePEM(t, "tls.key", "PRIVATE KEY", key),
	})

	conn, err := New(cfg).
		UseClientCertificate(&certificateSource{cert: clientLeaf(t, ca, "spiffe://example.org/ns/default/sa/other")}).
		Build()
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	require.Eventually(t, conn.IsConnected, 5*time.Second, 10*time.Millisecond)
}

func TestBuild_RefusesUnmappedIdentity(t *testing.T) {
	t.Parallel()
	ca := testhelpers.NewCA(t)
	ns := startMappingServer(t, ca)

	for name, source := range map[string]*certificateSource{
		"unknown SPIFFE ID": {cert: clientLeaf(t, ca, "spiffe://example.org/ns/default/sa/other")},
		"another CA":        {cert: clientLeaf(t, testhelpers.NewCA(t), billingID)},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			conn, err := New(tlsTestConfig(t, ns, ca, &tlsconfig.Client{})).UseClientCertificate(source).Build()
			require.NoError(t, err, "the connection keeps retrying in the background")
			t.Cleanup(conn.Close)
			require.Eventually(t, func() bool { return conn.LastError() != nil }, 5*time.Second, 10*time.Millisecond)
			require.False(t, conn.IsConnected())
		})
	}
}

func TestBuild_WithoutTLSSectionIgnoresSource(t *testing.T) {
	t.Parallel()
	b := New(&natsconfig.Config{}).UseClientCertificate(&certificateSource{})
	cfg, err := b.buildTLSConfig()
	require.NoError(t, err)
	require.Nil(t, cfg)

	explicit := &tls.Config{MinVersion: tls.VersionTLS13}
	cfg, err = New(&natsconfig.Config{TLS: &tlsconfig.Client{}}).UseTlsConfig(explicit).
		UseClientCertificate(&certificateSource{}).buildTLSConfig()
	require.NoError(t, err)
	require.Same(t, explicit, cfg)
}
