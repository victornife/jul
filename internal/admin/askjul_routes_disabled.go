// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build !askjul

package admin

func askJulRouteSpecs() []RouteSpec { return nil }
func initializeAskJul(s *Server) {
	_ = s.askJulRuntime
}
