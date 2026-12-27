// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package tlsconfig

import (
	"errors"
	"net/url"
	"time"

	"github.com/go-ozzo/ozzo-validation/v4/is"

	validationconfig "github.com/altessa-s/go-nomos/validation"
	validation "github.com/go-ozzo/ozzo-validation/v4"
)

// ProviderVault configures HashiCorp Vault PKI certificate provider.
// It integrates with Vault's PKI secrets engine to dynamically generate and manage
// certificates with automatic renewal. Supports Subject Alternative Names (SANs)
// for multi-domain, IP-based and URI-based certificates; a URI SAN carries a workload identity such as a SPIFFE ID.
type ProviderVault struct {
	// CommonName sets the certificate's common name (primary domain or service name)
	CommonName string `yaml:"commonName"`
	// Role specifies the PKI role in Vault that defines certificate constraints and policies
	Role string `yaml:"role"`
	// RenewBefore specifies when to renew the certificate before expiration
	RenewBefore time.Duration `yaml:"renewBefore" default:"30m"`
	// SubjectAlternativeNames contains additional DNS names for the certificate
	SubjectAlternativeNames []string `yaml:"subjectAlternativeNames"`
	// IPSubjectAlternativeNames contains IP addresses to include in the certificate
	IPSubjectAlternativeNames []string `yaml:"ipSubjectAlternativeNames"`
	// URISubjectAlternativeNames contains URIs to include in the certificate, such as the SPIFFE ID of the
	// workload. The PKI role must allow each of them in allowed_uri_sans.
	URISubjectAlternativeNames []string `yaml:"uriSubjectAlternativeNames"`
}

// Validate checks that the Vault provider configuration is valid.
// It ensures that required fields (role, common name) are provided and validates
// that IP addresses in Subject Alternative Names are properly formatted.
//
// Returns an error if validation fails.
func (l *ProviderVault) Validate() error {
	return validationconfig.ValidateStruct(l,
		validation.Field(&l.CommonName, validation.Required),
		validation.Field(&l.Role, validation.Required),
		validation.Field(&l.RenewBefore, validationconfig.NonNegativeDuration()),
		validation.Field(&l.SubjectAlternativeNames, validation.When(len(l.SubjectAlternativeNames) > 0,
			validation.Each(validation.Required))),
		validation.Field(&l.IPSubjectAlternativeNames, validation.When(len(l.IPSubjectAlternativeNames) > 0,
			validation.Each(is.IP))),
		validation.Field(&l.URISubjectAlternativeNames, validation.Each(validation.By(absoluteURI))),
	)
}

// absoluteURI reports whether value is an absolute URI with a scheme and a host or an opaque part, as a URI
// Subject Alternative Name must be. An empty value is an error.
func absoluteURI(value any) error {
	s, _ := value.(string)
	u, err := url.Parse(s)
	if s == "" || err != nil || u.Scheme == "" || (u.Host == "" && u.Opaque == "") {
		return errors.New("must be an absolute URI, for example spiffe://example.org/ns/default/sa/billing")
	}

	return nil
}
