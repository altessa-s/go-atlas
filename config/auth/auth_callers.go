// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package authconfig

import (
	"errors"
	"fmt"
	"slices"

	"github.com/altessa-s/go-atlas/auth/spiffe"

	validationconfig "github.com/altessa-s/go-nomos/validation"
	validation "github.com/go-ozzo/ozzo-validation/v4"
)

// clientAuthUsage is the extended key usage a caller certificate must assert.
const clientAuthUsage = "clientAuth"

// Caller is a workload allowed to call a service over mutual TLS: the SPIFFE ID
// its client certificate carries, the name its calls are recorded under and the
// scopes it is granted.
//
// Example:
//
//	callers:
//	  - name: billing
//	    spiffeID: spiffe://example.org/ns/apps/sa/billing
//	    scopes: ["invoices:read"]
type Caller struct {
	// Name identifies the caller: the subject of its principal, so audit
	// records and per-caller rules name it.
	Name string `yaml:"name"`

	// SpiffeID is the SPIFFE ID in the URI SAN of the caller's certificate,
	// spiffe://<trust-domain>/<path>.
	SpiffeID string `yaml:"spiffeID"`

	// Scopes are granted to the caller; a method that requires another scope
	// is denied.
	Scopes []string `yaml:"scopes"`
}

// Validate checks that the caller has a name, a SPIFFE ID and no empty scope.
func (c Caller) Validate() error {
	return validationconfig.ValidateStruct(&c,
		validation.Field(&c.Name, validation.Required),
		validation.Field(&c.SpiffeID, validation.Required),
		validation.Field(&c.Scopes, validation.Each(validation.Required)),
	)
}

// ValidateCallers checks a caller table against the certificate policy that
// names its callers. A caller is named by the SPIFFE ID of its certificate, so
// the policy must pin the trust domains, pin the CA that issues the IDs,
// require the clientAuth usage and re-check expiry on every call. Every caller
// must carry a SPIFFE ID of a pinned trust domain, and no name or ID may repeat.
//
// Errors name the offending field relative to the section that holds mtls and
// callers, such as "callers[1].spiffeID".
func ValidateCallers(m *MTLS, callers []Caller) error {
	if err := validateCallerPolicy(m); err != nil {
		return err
	}

	names := make(map[string]bool, len(callers))
	ids := make(map[string]bool, len(callers))
	for i, caller := range callers {
		id, err := spiffe.ParseID(caller.SpiffeID)
		if err != nil {
			return fmt.Errorf("callers[%d].spiffeID: %w", i, err)
		}
		if !slices.Contains(m.TrustDomains, id.TrustDomain) {
			return fmt.Errorf("callers[%d].spiffeID: trust domain %q is not in mtls.trustDomains", i, id.TrustDomain)
		}
		if names[caller.Name] || ids[id.String()] {
			return fmt.Errorf("callers[%d]: caller %q or SPIFFE ID %q is configured twice", i, caller.Name, caller.SpiffeID)
		}

		names[caller.Name], ids[id.String()] = true, true
	}

	return nil
}

// validateCallerPolicy refuses a policy weaker than the naming of callers
// relies on: only the CA that issues each workload its own SPIFFE ID may vouch
// for one, and a connection must not outlive its certificate.
func validateCallerPolicy(m *MTLS) error {
	switch {
	case m == nil:
		return errors.New("mtls: callers are named by their client certificate: configure mtls")
	case len(m.TrustDomains) == 0 || m.AllowAnyTrustDomain:
		return errors.New("mtls: callers are named by their SPIFFE ID: pin trustDomains and leave allowAnyTrustDomain off")
	case len(m.AllowedIssuerCNs) == 0 && len(m.IssuerKeyIDs) == 0:
		return errors.New("mtls: pin the issuing CA with allowedIssuerCNs or issuerKeyIDs")
	case !slices.Contains(m.RequiredEKUs, clientAuthUsage):
		return errors.New("mtls.requiredEKUs must include clientAuth")
	case !m.CheckExpiry:
		return errors.New("mtls.checkExpiry must stay on: a connection must not outlive its certificate")
	}

	return nil
}
