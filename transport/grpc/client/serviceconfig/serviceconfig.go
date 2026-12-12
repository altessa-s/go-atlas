// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package serviceconfig

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
)

// Default retry policy. A call is attempted at most three times, the backoff
// grows from 0.1s to at most 1s, and only UNAVAILABLE is retried: gRPC can
// return DEADLINE_EXCEEDED after the server finished the call, so retrying it
// can act twice.
const (
	DefaultMaxAttempts       = 3
	DefaultInitialBackoff    = 100 * time.Millisecond
	DefaultMaxBackoff        = time.Second
	DefaultBackoffMultiplier = 2.0
	// DefaultMaxTokens and DefaultTokenRatio configure retry throttling: each
	// failure takes a token, each success returns DefaultTokenRatio of one,
	// and retries pause while fewer than half of DefaultMaxTokens remain.
	DefaultMaxTokens  = 10.0
	DefaultTokenRatio = 0.1
)

// DefaultIdempotencyKeyField is the request field whose presence marks a
// mutation that the server deduplicates (AIP-155), and so may be retried.
const DefaultIdempotencyKeyField = "request_id"

// readPrefixes are the method name prefixes of the AIP read methods.
var readPrefixes = []string{"Get", "List", "BatchGet", "Search"}

// Document is the part of a gRPC service config that this package builds and
// checks. Keys it does not model are dropped by [Parse].
type Document struct {
	LoadBalancingConfig []map[string]struct{} `json:"loadBalancingConfig,omitempty"`
	MethodConfig        []MethodEntry         `json:"methodConfig,omitempty"`
	RetryThrottling     *RetryThrottling      `json:"retryThrottling,omitempty"`
}

// MethodEntry is the per-method entry of a service config.
type MethodEntry struct {
	Name        []Name       `json:"name"`
	RetryPolicy *RetryPolicy `json:"retryPolicy,omitempty"`
}

// Name selects the methods a [MethodEntry] applies to. An empty Method
// selects every method of the service.
type Name struct {
	Service string `json:"service,omitempty"`
	Method  string `json:"method,omitempty"`
}

// RetryPolicy is the retry policy of a [MethodEntry]. Durations use the
// protobuf JSON notation ("0.100000000s").
type RetryPolicy struct {
	MaxAttempts          int      `json:"maxAttempts"`
	InitialBackoff       string   `json:"initialBackoff"`
	MaxBackoff           string   `json:"maxBackoff"`
	BackoffMultiplier    float64  `json:"backoffMultiplier"`
	RetryableStatusCodes []string `json:"retryableStatusCodes"`
}

// RetryThrottling stops retries while a server fails.
type RetryThrottling struct {
	MaxTokens  float64 `json:"maxTokens"`
	TokenRatio float64 `json:"tokenRatio"`
}

// DefaultRetryPolicy returns the retry policy built from the package defaults.
func DefaultRetryPolicy() RetryPolicy {
	return RetryPolicy{
		MaxAttempts:          DefaultMaxAttempts,
		InitialBackoff:       Duration(DefaultInitialBackoff),
		MaxBackoff:           Duration(DefaultMaxBackoff),
		BackoffMultiplier:    DefaultBackoffMultiplier,
		RetryableStatusCodes: []string{"UNAVAILABLE"},
	}
}

// DefaultRetryThrottling returns the retry throttling built from the package
// defaults.
func DefaultRetryThrottling() RetryThrottling {
	return RetryThrottling{MaxTokens: DefaultMaxTokens, TokenRatio: DefaultTokenRatio}
}

// Duration formats d in the protobuf JSON notation that gRPC service configs
// require.
func Duration(d time.Duration) string {
	return fmt.Sprintf("%d.%09ds", d/time.Second, d%time.Second)
}

// RegisteredServices returns the services registered in
// protoregistry.GlobalFiles whose full name starts with prefix, such as
// "acme.inventory.", sorted by full name: the services of the generated
// packages a binary links.
func RegisteredServices(prefix string) []protoreflect.ServiceDescriptor {
	var services []protoreflect.ServiceDescriptor
	protoregistry.GlobalFiles.RangeFiles(func(file protoreflect.FileDescriptor) bool {
		for i := range file.Services().Len() {
			if service := file.Services().Get(i); strings.HasPrefix(string(service.FullName()), prefix) {
				services = append(services, service)
			}
		}
		return true
	})
	slices.SortFunc(services, func(a, b protoreflect.ServiceDescriptor) int {
		return strings.Compare(string(a.FullName()), string(b.FullName()))
	})
	return services
}

// Retryable returns the methods of services that a client may retry, sorted by
// full name: the unary AIP reads (Get, List, BatchGet and Search methods) and
// the unary methods whose request holds the idempotency key field. A
// streaming method is never retryable.
func Retryable(services []protoreflect.ServiceDescriptor, opt ...Option) []protoreflect.MethodDescriptor {
	opts := newOptions(opt...)
	var methods []protoreflect.MethodDescriptor
	for _, service := range services {
		for i := range service.Methods().Len() {
			if m := service.Methods().Get(i); opts.retryable(m) {
				methods = append(methods, m)
			}
		}
	}
	slices.SortFunc(methods, func(a, b protoreflect.MethodDescriptor) int {
		return strings.Compare(string(a.FullName()), string(b.FullName()))
	})
	return methods
}

// Build returns the service config of services: round-robin load balancing,
// the default retry policy on every [Retryable] method and the default retry
// throttling.
func Build(services []protoreflect.ServiceDescriptor, opt ...Option) Document {
	cfg := Document{
		LoadBalancingConfig: []map[string]struct{}{{"round_robin": {}}},
		RetryThrottling:     new(DefaultRetryThrottling()),
	}
	methods := Retryable(services, opt...)
	if len(methods) == 0 {
		return cfg
	}
	names := make([]Name, 0, len(methods))
	for _, m := range methods {
		names = append(names, Name{Service: string(m.Parent().FullName()), Method: string(m.Name())})
	}
	cfg.MethodConfig = []MethodEntry{{Name: names, RetryPolicy: new(DefaultRetryPolicy())}}
	return cfg
}

// Marshal returns cfg as indented JSON with a trailing newline, the form of a
// published service config file.
func Marshal(cfg Document) ([]byte, error) {
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(data, '\n'), nil
}

// Parse decodes a service config.
func Parse(data []byte) (Document, error) {
	var cfg Document
	if err := json.NewDecoder(bytes.NewReader(data)).Decode(&cfg); err != nil {
		return Document{}, fmt.Errorf("decode service config: %w", err)
	}
	return cfg, nil
}

// Check reports every way cfg departs from the policy: a retry policy or a
// throttling other than the defaults, a name that selects a whole service, an
// unknown method, a method that is not [Retryable], and a retryable method
// without a retry policy.
func Check(cfg Document, services []protoreflect.ServiceDescriptor, opt ...Option) error {
	opts := newOptions(opt...)
	var errs []error
	if cfg.RetryThrottling == nil || *cfg.RetryThrottling != DefaultRetryThrottling() {
		errs = append(errs, fmt.Errorf("retryThrottling must be %+v", DefaultRetryThrottling()))
	}

	known := map[string]protoreflect.MethodDescriptor{}
	for _, service := range services {
		for i := range service.Methods().Len() {
			m := service.Methods().Get(i)
			known[string(m.FullName())] = m
		}
	}
	covered := map[string]bool{}
	for _, mc := range cfg.MethodConfig {
		if mc.RetryPolicy == nil {
			continue
		}
		if !equalPolicy(*mc.RetryPolicy, DefaultRetryPolicy()) {
			errs = append(errs, fmt.Errorf("retry policy of %v must be %+v", mc.Name, DefaultRetryPolicy()))
		}
		for _, name := range mc.Name {
			full := name.Service + "." + name.Method
			m, ok := known[full]
			switch {
			case name.Method == "":
				errs = append(errs, fmt.Errorf("retry policy names the whole service %q", name.Service))
			case !ok:
				errs = append(errs, fmt.Errorf("retry policy names the unknown method %s", full))
			case !opts.retryable(m):
				errs = append(errs, fmt.Errorf("retry policy names %s, which is neither a read nor protected by %s", full, opts.keyField))
			default:
				covered[full] = true
			}
		}
	}
	for _, m := range Retryable(services, opt...) {
		if !covered[string(m.FullName())] {
			errs = append(errs, fmt.Errorf("retryable method %s has no retry policy", m.FullName()))
		}
	}
	return errors.Join(errs...)
}

func equalPolicy(a, b RetryPolicy) bool {
	return a.MaxAttempts == b.MaxAttempts && a.InitialBackoff == b.InitialBackoff && a.MaxBackoff == b.MaxBackoff &&
		a.BackoffMultiplier == b.BackoffMultiplier && slices.Equal(a.RetryableStatusCodes, b.RetryableStatusCodes)
}
