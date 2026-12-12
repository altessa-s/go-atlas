// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

// Package deadline provides a gRPC server interceptor that keeps every call
// bounded in time.
//
// gRPC sets no deadline by default, so a client that forgets one can hold a
// handler, its database transaction and its calls to other services for as
// long as the work takes. The interceptor has two modes:
//
//   - Without a limit it refuses a call that carries no deadline with
//     InvalidArgument and [ErrMissingDeadline] as the cause. A service behind
//     other services uses this mode: the caller owns the time budget and
//     passes it on through the context.
//   - With [WithLimit] it bounds every call to the limit: a call without a
//     deadline, or with a later one, gets a deadline the limit away. A service
//     at the edge, which takes calls from applications, uses this mode.
//
// The gRPC health and reflection services are always exempt. Register the
// interceptor inside errstatus, whose finalizer adds the domain to the
// ErrorInfo of the refusal.
//
// Example:
//
//	server := grpc.NewServer(
//	    grpc.UnaryInterceptor(deadline.ServerUnaryInterceptor()),
//	)
package deadline
