// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package validators

import (
	"net/netip"

	coreerrs "github.com/altessa-s/go-atlas-core/errors"
	configvalidators "github.com/altessa-s/go-atlas/config/validators"
	validation "github.com/go-ozzo/ozzo-validation/v4"
)

// CIDRPrefix requires an IPv4 or IPv6 prefix with an explicit prefix length.
var CIDRPrefix = validation.By(func(value any) error {
	raw, _ := value.(string)
	_, err := netip.ParsePrefix(raw)
	return coreerrs.Wrap(err, "must be a valid CIDR prefix (e.g. 10.0.0.0/8)")
})

// HTTPSURL delegates to the public [configvalidators.HTTPSURL] rule.
func HTTPSURL(allowHTTP, allowLoopbackHTTP bool) validation.Rule {
	return configvalidators.HTTPSURL(allowHTTP, allowLoopbackHTTP)
}
