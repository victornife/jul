// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package middleware

import (
	"context"
	"net/http"
)

type clientPathKey struct{}

// WithClientPath records the path the client sent before a location rewrite
// changed r.URL.Path, so a later layer can attribute its work to the path the
// client asked for. Callers attach it only when the path changed. The first
// recorded path wins: a request dispatched again keeps the client's path. The
// access-log record, which completes above the router, receives it through
// the request scope.
func WithClientPath(r *http.Request, path string) *http.Request {
	if ClientPathFrom(r.Context()) != "" {
		return r
	}
	if scope := requestScopeFrom(r.Context()); scope != nil && scope.clientPath != nil {
		scope.clientPath.v.CompareAndSwap(nil, &path)
	}
	return r.WithContext(context.WithValue(r.Context(), clientPathKey{}, path))
}

// ClientPathFrom returns the path WithClientPath recorded, or "" when no
// rewrite changed the request's path.
func ClientPathFrom(ctx context.Context) string {
	p, _ := ctx.Value(clientPathKey{}).(string)
	return p
}

// recordedClientPath returns the client path a rewrite below the access-log
// middleware recorded in the request scope, or "".
func recordedClientPath(ctx context.Context) string {
	if scope := requestScopeFrom(ctx); scope != nil && scope.clientPath != nil {
		if p := scope.clientPath.v.Load(); p != nil {
			return *p
		}
	}
	return ""
}
