// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package auth_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"regexp"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/altessa-s/go-atlas/auth/principal"
	"github.com/altessa-s/go-atlas/transport/grpc/interceptors/auth"

	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

const connectionMethod = "/test.Service/Method"

func TestConnectionAuthentication(t *testing.T) {
	t.Parallel()
	const secret = "test-private-credential"
	for _, header := range []string{"", "Bearer " + secret} {
		name := "without metadata"
		if header != "" {
			name = "ignores bearer header"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			if header != "" {
				ctx = metadata.NewIncomingContext(ctx, metadata.Pairs("authorization", header, "user-agent", "test-client"))
			}
			want := principal.Principal{Subject: "client"}
			var request auth.Request
			var calls, clientCalls int
			var logs bytes.Buffer
			log := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
			before := time.Now()
			intercept := auth.ServerUnaryInterceptor(
				auth.WithConnectionAuth(), auth.WithLogger(log),
				auth.WithTokenExtractor(auth.TokenExtractorFunc(func(context.Context) (string, error) {
					t.Fatal("connection authentication called the token extractor")
					return "", nil
				})),
				auth.WithAuthFn(auth.AuthFunc(func(_ context.Context, req auth.Request) (any, error) {
					calls++
					request = req
					return want, nil
				})),
				auth.WithClientAuth(auth.ClientAuthFunc(func(ctx context.Context, creds auth.Credentials) (context.Context, error) {
					clientCalls++
					got, ok := auth.CredentialsFromContext(ctx)
					require.True(t, ok)
					require.Equal(t, creds, got)
					require.NotContains(t, creds.Headers, "authorization")
					return ctx, nil
				})),
			)
			resp, err := intercept(ctx, nil, &grpc.UnaryServerInfo{FullMethod: connectionMethod}, func(ctx context.Context, _ any) (any, error) {
				creds, ok := auth.CredentialsFromContext(ctx)
				require.True(t, ok)
				require.Equal(t, request.Base, creds.Base)
				require.Equal(t, want, creds.Data)
				p, ok := principal.FromContext(ctx)
				require.True(t, ok)
				return p, nil
			})
			require.NoError(t, err)
			require.Equal(t, want, resp)
			require.Equal(t, 1, calls)
			require.Equal(t, 1, clientCalls)
			require.Equal(t, auth.MethodCertificate, request.AuthMethod)
			require.True(t, request.IsCertificate())
			require.False(t, request.IsToken())
			require.Nil(t, request.Payload)
			require.Equal(t, "test.Service", request.ServiceName)
			require.Equal(t, "Method", request.MethodName)
			require.Equal(t, connectionMethod, request.FullyMethodName)
			require.WithinRange(t, request.AuthenticatedAt, before, time.Now())
			require.NotNil(t, request.UserAgent)
			if header != "" {
				require.Equal(t, "test-client", request.UserAgent.UserAgent)
			}
			require.NotContains(t, logs.String(), secret)
		})
	}
}

func TestConnectionAuthenticationCallbackErrors(t *testing.T) {
	t.Parallel()
	const private = "private diagnostic"
	detailed, err := status.New(codes.PermissionDenied, private).WithDetails(&errdetails.ErrorInfo{Reason: private})
	require.NoError(t, err)
	for _, tc := range []struct {
		name string
		err  error
		code codes.Code
	}{
		{name: "plain", err: errors.New(private), code: codes.Unauthenticated},
		{name: "status", err: status.Error(codes.FailedPrecondition, private), code: codes.FailedPrecondition},
		{name: "details", err: detailed.Err(), code: codes.PermissionDenied},
	} {
		for _, stage := range []string{"authenticate", "client"} {
			t.Run(tc.name+"/"+stage, func(t *testing.T) {
				t.Parallel()
				var logs bytes.Buffer
				intercept := auth.ServerUnaryInterceptor(
					auth.WithConnectionAuth(), auth.WithLogger(slog.New(slog.NewTextHandler(&logs, nil))),
					auth.WithAuthFn(auth.AuthFunc(func(context.Context, auth.Request) (any, error) {
						if stage == "authenticate" {
							return nil, tc.err
						}
						return "client", nil
					})),
					auth.WithClientAuth(auth.ClientAuthFunc(func(ctx context.Context, _ auth.Credentials) (context.Context, error) {
						require.Equal(t, "client", stage)
						return ctx, tc.err
					})),
				)
				_, err := intercept(t.Context(), nil, &grpc.UnaryServerInfo{FullMethod: connectionMethod}, nil)
				require.ErrorIs(t, err, tc.err)
				st := status.Convert(err)
				require.Equal(t, tc.code, st.Code())
				require.Equal(t, tc.code.String(), st.Message())
				require.Empty(t, st.Details())
				require.Contains(t, logs.String(), "classification="+tc.code.String())
				require.NotContains(t, logs.String(), private)
			})
		}
	}
}

func TestConnectionAuthenticationIgnoresConfiguredMethods(t *testing.T) {
	t.Parallel()
	const exact = "/test.Service/Ignored"
	const pattern = "/health.Service/Check"
	intercept := auth.ServerUnaryInterceptor(
		auth.WithConnectionAuth(), auth.WithIgnoreMethods(exact),
		auth.WithIgnorePatterns(regexp.MustCompile(`(?i)^/health\.Service/`)),
	)
	for _, method := range []string{exact, pattern} {
		resp, err := intercept(t.Context(), nil, &grpc.UnaryServerInfo{FullMethod: method}, func(ctx context.Context, _ any) (any, error) {
			_, ok := auth.CredentialsFromContext(ctx)
			require.False(t, ok)
			return "handled", nil
		})
		require.NoError(t, err)
		require.Equal(t, "handled", resp)
	}
}

func TestAuthenticationRequiresConfiguredCredentials(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		opts []auth.Option
		msg  string
	}{
		{name: "connection without callback", opts: []auth.Option{auth.WithConnectionAuth()}, msg: "Unauthenticated"},
		{
			name: "token mode without token",
			opts: []auth.Option{
				auth.WithTokenExtractor(auth.TokenExtractorFunc(func(context.Context) (string, error) { return "", nil })),
				auth.WithAuthFn(auth.AuthFunc(func(context.Context, auth.Request) (any, error) { return "unexpected callback", nil })),
			},
			msg: "Missing or invalid Bearer token",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := auth.ServerUnaryInterceptor(tc.opts...)(t.Context(), nil, &grpc.UnaryServerInfo{FullMethod: connectionMethod}, nil)
			require.Equal(t, codes.Unauthenticated, status.Code(err))
			require.Equal(t, tc.msg, status.Convert(err).Message())
		})
	}
}
