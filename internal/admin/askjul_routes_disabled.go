// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build !askjul || !console

package admin

func askJulRouteSpecs() []RouteSpec { return nil }
func initializeAskJul(s *Server) {
	_ = s.askJulRuntime
}
