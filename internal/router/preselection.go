// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package router

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"reflect"
	"slices"

	"jul/internal/middleware"
	"jul/internal/websocketx"
)

type preselectionKey struct{}

type preselection struct {
	router         *Router
	addr           string
	server         *serverRoute
	location       *locationRoute
	matchedHost    bool
	method         string
	host           string
	proto          string
	protoMajor     int
	protoMinor     int
	tls            bool
	extended       bool
	url            *url.URL
	header         http.Header
	body           io.ReadCloser
	contentLength  int64
	transferCoding []string
}

// PreselectFor provides the selected location to an outer response middleware.
// It must be placed after request-mutating middleware and immediately outside
// a request-transparent compression layer and this router's ForPreselected
// handler.
// A change to routing or framing inputs before dispatch fails closed.
func (r *Router) PreselectFor(addr string) middleware.Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			selection := &preselection{
				router: r, addr: addr, method: req.Method, host: req.Host,
				proto: req.Proto, protoMajor: req.ProtoMajor, protoMinor: req.ProtoMinor,
				tls: req.TLS != nil, extended: websocketx.IsExtendedRequest(req),
			}
			routingRequest := req
			if req.Method == http.MethodConnect {
				if websocketx.ValidExtendedRequest(req) {
					routingRequest = websocketx.AsApplicationRequest(req)
				} else {
					routingRequest = nil
				}
			}
			if ar := r.byAddr[addr]; ar != nil && routingRequest != nil {
				selection.server, selection.matchedHost = ar.match(req.Host)
				if selection.server != nil && (selection.server.redirectHTTPS == 0 || req.TLS != nil) {
					canonicalizeRequest(routingRequest)
					selection.location = selection.server.selectLocation(routingRequest)
				}
			}
			if req.URL != nil {
				copiedURL := *req.URL
				selection.url = &copiedURL
			}
			selection.header = req.Header.Clone()
			selection.body = req.Body
			selection.contentLength = req.ContentLength
			selection.transferCoding = slices.Clone(req.TransferEncoding)
			ctx := context.WithValue(req.Context(), preselectionKey{}, selection)
			next.ServeHTTP(w, req.WithContext(ctx))
		})
	}
}

// PreselectedLocation returns declaration coordinates for a matched location.
// Redirects, unmatched requests and invalid CONNECT have no selected location.
func PreselectedLocation(req *http.Request) (serverIndex, locationIndex int, ok bool) {
	s, _ := req.Context().Value(preselectionKey{}).(*preselection)
	if s == nil || s.server == nil || s.location == nil {
		return 0, 0, false
	}
	return s.server.index, s.location.index, true
}

// PreselectedRouteHasPlugins reports plugins on the compiled selected route.
// It is only one part of evaluating compatibility with response middleware.
func PreselectedRouteHasPlugins(req *http.Request) (hasPlugins, ok bool) {
	s, _ := req.Context().Value(preselectionKey{}).(*preselection)
	if s == nil || s.server == nil || s.location == nil {
		return false, false
	}
	return s.server.hasPlugins || s.location.hasPlugins, true
}

// ForPreselected verifies the earlier selection before dispatch. It must be
// paired with PreselectFor on the same router and listen address.
func (r *Router) ForPreselected(addr string) http.Handler {
	return r.forListener(addr, true)
}

func (r *Router) preselectionValid(addr string, req *http.Request) bool {
	s, _ := req.Context().Value(preselectionKey{}).(*preselection)
	if s == nil {
		return false
	}
	if s.router != r || s.addr != addr || s.method != req.Method || s.host != req.Host ||
		s.proto != req.Proto || s.protoMajor != req.ProtoMajor || s.protoMinor != req.ProtoMinor ||
		s.tls != (req.TLS != nil) || s.extended != websocketx.IsExtendedRequest(req) || !reflect.DeepEqual(s.url, req.URL) ||
		!reflect.DeepEqual(s.header, req.Header) || s.contentLength != req.ContentLength ||
		!slices.Equal(s.transferCoding, req.TransferEncoding) {
		return false
	}
	if s.body == nil || req.Body == nil {
		return s.body == nil && req.Body == nil
	}
	return reflect.ValueOf(s.body).Comparable() && reflect.ValueOf(req.Body).Comparable() && s.body == req.Body
}
