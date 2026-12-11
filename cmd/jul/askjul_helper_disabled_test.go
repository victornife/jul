// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build !askjul

package main

import "testing"

func TestAskJulHelperDisabledBuildIgnoresAllArguments(t *testing.T) {
	for _, args := range [][]string{nil, {"__askjul-helper"}, {"version"}} {
		if handled, code := runAskJulHelper(args); handled || code != 0 {
			t.Fatalf("disabled helper args %v = handled %t, code %d", args, handled, code)
		}
	}
}
