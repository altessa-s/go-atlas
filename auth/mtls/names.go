// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package mtls

import (
	"context"
	"crypto/x509"
	"errors"
	"strings"

	"github.com/altessa-s/go-atlas/auth/principal"

	coreerrs "github.com/altessa-s/go-atlas-core/errors"
)

// ErrNameNotAllowed indicates that the certificate matched no name passed to [AllowedNames].
var ErrNameNotAllowed = errors.New("mtls: client certificate name not allowed")

// AllowedNames returns a validator and identity function for a classic-PKI name pin.
// DNS SANs take precedence over the Subject Common Name, which is used only when
// there are no DNS SANs. Matches are exact apart from ASCII letter case. The
// first matching name in allowlist order becomes the lowercased principal subject.
//
// Names must be ASCII DNS names with no trailing dot or wildcard. An empty list,
// an invalid name, or a case-insensitive duplicate is an invalid argument.
// Use [WithInsecureAnyTrustDomain] when the TLS trust pool is dedicated to these clients.
func AllowedNames(names ...string) (CertValidator, IdentityFunc, error) {
	if len(names) == 0 {
		return nil, nil, coreerrs.Wrap(coreerrs.ErrInvalidArgument, "at least one certificate name is required")
	}
	allowed := make([]string, 0, len(names))
	seen := make(map[string]struct{}, len(names))
	for i, name := range names {
		if !validDNSPin(name) {
			return nil, nil, coreerrs.Wrapf(coreerrs.ErrInvalidArgument, "invalid certificate name at index %d", i)
		}
		name = strings.ToLower(name)
		if _, duplicate := seen[name]; duplicate {
			return nil, nil, coreerrs.Wrapf(coreerrs.ErrInvalidArgument, "duplicate certificate name at index %d", i)
		}
		seen[name] = struct{}{}
		allowed = append(allowed, name)
	}
	validate := func(_ context.Context, cert *x509.Certificate) error {
		if matchAllowedName(cert, allowed) == "" {
			return ErrNameNotAllowed
		}
		return nil
	}
	identity := func(cert *x509.Certificate) (any, error) {
		name := matchAllowedName(cert, allowed)
		if name == "" {
			return nil, ErrNameNotAllowed
		}
		return principal.Principal{Subject: name}, nil
	}
	return validate, identity, nil
}

func validDNSPin(name string) bool {
	if len(name) == 0 || len(name) > 253 {
		return false
	}
	for label := range strings.SplitSeq(name, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for i := range len(label) {
			b := lowerASCII(label[i])
			valid := b >= 'a' && b <= 'z' || b >= '0' && b <= '9' || b == '-'
			if !valid {
				return false
			}
		}
	}
	return true
}

func matchAllowedName(cert *x509.Certificate, allowed []string) string {
	if cert == nil {
		return ""
	}
	names := cert.DNSNames
	if len(names) == 0 {
		names = []string{cert.Subject.CommonName}
	}
	for _, pin := range allowed {
		for _, name := range names {
			if equalDNSPin(name, pin) {
				return pin
			}
		}
	}
	return ""
}

// equalDNSPin compares against an already validated, lowercase ASCII pin.
func equalDNSPin(name, pin string) bool {
	if len(name) != len(pin) {
		return false
	}
	for i := range len(name) {
		if lowerASCII(name[i]) != pin[i] {
			return false
		}
	}
	return true
}

func lowerASCII(b byte) byte {
	if b >= 'A' && b <= 'Z' {
		return b + ('a' - 'A')
	}
	return b
}
