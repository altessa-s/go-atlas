// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

// Package validators provides reusable ozzo-validation rules for configuration fields.
//
// # Endpoint URLs
//
// Use [HTTPSURL] for scheme validation or [HTTPSEndpointURL] to also check the
// hostname and URL components. Pair either rule with validation.Required when
// the field is mandatory.
//
//	validation.Validate(endpoint, validation.Required, validators.HTTPSEndpointURL(false, true))
package validators
