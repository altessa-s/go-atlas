// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package factory

import (
	"crypto/x509"
	"errors"
	"fmt"
	"slices"

	"github.com/altessa-s/go-atlas/auth/principal"
	"github.com/altessa-s/go-atlas/auth/scope"
	"github.com/altessa-s/go-atlas/auth/spiffe"

	coreerrs "github.com/altessa-s/go-atlas-core/errors"
	coremtls "github.com/altessa-s/go-atlas/auth/mtls"
	authconfig "github.com/altessa-s/go-atlas/config/auth"
)

// ErrUnknownCaller rejects a verified certificate whose SPIFFE ID no configured
// caller has.
var ErrUnknownCaller = errors.New("mtls/factory: no caller is configured for the certificate SPIFFE ID")

// CallerOptions returns [Builder.Options] plus an identity that names the
// caller of a connection from a caller table. The verified certificate must
// carry exactly one URI SAN, the SPIFFE ID of a configured caller; the
// identity is then a [principal.Principal] with the caller's name as subject
// and its grants as scopes. Any other certificate fails with
// [ErrUnknownCaller] or a [spiffe] error.
//
// registry holds the scopes the service's methods require. A grant of a scope
// no method requires is refused as a misspelling, with
// [coreerrs.ErrInvalidArgument]. Validate the table first with
// [authconfig.ValidateCallers].
func (b *Builder) CallerOptions(callers []authconfig.Caller, registry *scope.Registry) ([]coremtls.Option, error) {
	opts, err := b.Options()
	if err != nil {
		return nil, err
	}

	table, err := principalsBySpiffeID(callers, registry)
	if err != nil {
		return nil, err
	}

	identity := func(cert *x509.Certificate) (any, error) {
		id, idErr := spiffe.IDFromCertificate(cert)
		if idErr != nil {
			return nil, idErr
		}

		caller, ok := table[id.String()]
		if !ok {
			return nil, ErrUnknownCaller
		}

		caller.Scopes = slices.Clone(caller.Scopes)

		return caller, nil
	}

	return append(opts, coremtls.WithIdentity(identity)), nil
}

// principalsBySpiffeID maps every caller's SPIFFE ID to its principal.
func principalsBySpiffeID(callers []authconfig.Caller, registry *scope.Registry) (map[string]principal.Principal, error) {
	if registry == nil {
		return nil, fmt.Errorf("mtls/factory: scope registry is required: %w", coreerrs.ErrInvalidArgument)
	}

	known := make(map[scope.Scope]bool)
	for _, required := range registry.All() {
		known[required] = true
	}

	out := make(map[string]principal.Principal, len(callers))
	for _, caller := range callers {
		for _, granted := range caller.Scopes {
			if !known[granted] {
				return nil, fmt.Errorf("mtls/factory: caller %s is granted %q, which no method requires: %w",
					caller.Name, granted, coreerrs.ErrInvalidArgument)
			}
		}

		id, err := spiffe.ParseID(caller.SpiffeID)
		if err != nil {
			return nil, fmt.Errorf("mtls/factory: caller %s: %w", caller.Name, err)
		}

		out[id.String()] = principal.Principal{Subject: caller.Name, Scopes: slices.Clone(caller.Scopes)}
	}

	return out, nil
}
