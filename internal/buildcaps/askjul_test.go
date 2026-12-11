// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build askjul

package buildcaps

import "testing"

func TestAskJulCapabilityIsBuildTagged(t *testing.T) {
	if !Compiled().AskJul {
		t.Fatal("ask_jul capability is false in an askjul build")
	}
	for _, flag := range Compiled().Named() {
		if flag.Name == "ask_jul" && !flag.Enabled {
			t.Fatal("named ask_jul capability is false in an askjul build")
		}
	}
}
