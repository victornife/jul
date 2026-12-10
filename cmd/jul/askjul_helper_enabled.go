// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build askjul

package main

import (
	"os"

	"jul/internal/askjul"
)

func runAskJulHelper(args []string) (bool, int) {
	if len(args) == 0 || args[0] != "__askjul-helper" {
		return false, 0
	}
	if len(args) != 1 {
		return true, 2
	}
	if err := askjul.RunHelper(os.Stdin, os.Stdout); err != nil {
		return true, 1
	}
	return true, 0
}
