// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package validators

import (
	"errors"
	"net"
	"net/url"
	"strings"

	validation "github.com/go-ozzo/ozzo-validation/v4"
)

// HTTPSURL accepts an empty string or an absolute HTTPS URL with an authority.
// allowHTTP permits HTTP on any host. allowLoopbackHTTP permits HTTP on
// localhost and loopback IPs. Use [HTTPSEndpointURL] for stricter endpoint checks.
func HTTPSURL(allowHTTP, allowLoopbackHTTP bool) validation.Rule {
	return httpsURL(allowHTTP, allowLoopbackHTTP, false)
}

// HTTPSEndpointURL applies the same scheme policy as [HTTPSURL] and, for nonempty
// strings, requires a hostname and rejects userinfo, queries, and fragments,
// including empty query and fragment delimiters.
func HTTPSEndpointURL(allowHTTP, allowLoopbackHTTP bool) validation.Rule {
	return httpsURL(allowHTTP, allowLoopbackHTTP, true)
}

func httpsURL(allowHTTP, allowLoopbackHTTP, endpointOnly bool) validation.Rule {
	return validation.By(func(value any) error {
		raw, ok := value.(string)
		if ok && raw == "" {
			return nil
		}
		u, err := url.Parse(raw)
		if err != nil || u.Host == "" {
			return errors.New("must be an absolute https:// URL")
		}
		host := u.Hostname()
		if endpointOnly && (host == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || strings.Contains(raw, "#")) {
			return errors.New("must have a hostname and no userinfo, query, or fragment")
		}
		if u.Scheme == "https" {
			return nil
		}
		if u.Scheme == "http" && (allowHTTP || (allowLoopbackHTTP && (strings.EqualFold(host, "localhost") || net.ParseIP(host).IsLoopback()))) {
			return nil
		}
		return errors.New("must use https:// (set allowInsecureHTTP to permit http://)")
	})
}
