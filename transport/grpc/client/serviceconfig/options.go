// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package serviceconfig

//go:generate go tool optgen generate --type=options

import (
	"slices"
	"strings"

	"google.golang.org/protobuf/reflect/protoreflect"
)

// options holds the rules that decide which methods are retryable.
type options struct {
	// WithIdempotencyKeyField sets the request field that marks a mutation the server deduplicates.
	keyField protoreflect.Name `opt:"IdempotencyKeyField" optgen:"default=DefaultIdempotencyKeyField"`
	// WithNaturalKeyMethods adds methods, by full name ("pkg.Service.Method"), that the server makes idempotent by a
	// natural key of the request rather than by the idempotency key field.
	naturalKeyMethods []string `optgen:"append"`
}

func (o *options) retryable(m protoreflect.MethodDescriptor) bool {
	if m.IsStreamingClient() || m.IsStreamingServer() {
		return false
	}
	name := string(m.Name())
	for _, prefix := range readPrefixes {
		if strings.HasPrefix(name, prefix) {
			return true
		}
	}
	if field := m.Input().Fields().ByName(o.keyField); field != nil && field.Kind() == protoreflect.StringKind && !field.IsList() {
		return true
	}
	return slices.Contains(o.naturalKeyMethods, string(m.FullName()))
}
