// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package mtls

import (
	"fmt"

	"github.com/altessa-s/go-atlas/auth/principal"
	"github.com/altessa-s/go-atlas/auth/scope"
	"github.com/altessa-s/go-atlas/transport/grpc/interceptors/auth"

	coreerrs "github.com/altessa-s/go-atlas-core/errors"
	coremtls "github.com/altessa-s/go-atlas/auth/mtls"
)

// CallerAuth returns the authentication and authorization of a server whose
// callers are named by their client certificate. opts must name the caller as
// a [principal.Principal], as the options of the mtls factory's CallerOptions
// do. The principal's scopes are matched exactly against the scope registry
// requires for the method.
//
// An unauthenticated peer fails with codes.Unauthenticated, as in [AuthFunc];
// a method whose scope the caller is not granted fails with
// codes.PermissionDenied. Pass the pair to the server's connection auth.
func CallerAuth(registry *scope.Registry, opts ...coremtls.Option) (auth.AuthFunc, auth.ClientAuth, error) {
	if registry == nil {
		return nil, nil, fmt.Errorf("mtls: scope registry is required: %w", coreerrs.ErrInvalidArgument)
	}

	authenticate, err := AuthFunc(opts...)
	if err != nil {
		return nil, nil, err
	}

	scopesOf := func(p principal.Principal) []scope.Scope { return p.Scopes }
	enforcer := scope.NewEnforcer(registry, scope.ScopeAuthorizer(scopesOf, scope.Exact()))

	return authenticate, auth.ScopeClientAuthPrincipal(enforcer), nil
}
