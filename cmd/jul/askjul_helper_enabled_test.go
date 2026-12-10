// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build askjul

package main

import (
	"os"
	"testing"
)

func TestAskJulHelperEnabledDispatch(t *testing.T) {
	if handled, code := runAskJulHelper([]string{"version"}); handled || code != 0 {
		t.Fatalf("ordinary command = handled %t, code %d", handled, code)
	}
	if handled, code := runAskJulHelper([]string{"__askjul-helper", "extra"}); !handled || code != 2 {
		t.Fatalf("extra helper argument = handled %t, code %d", handled, code)
	}

	input, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	original := os.Stdin
	os.Stdin = input
	defer func() {
		os.Stdin = original
		_ = input.Close()
	}()
	if handled, code := runAskJulHelper([]string{"__askjul-helper"}); !handled || code != 1 {
		t.Fatalf("malformed helper input = handled %t, code %d", handled, code)
	}
}
