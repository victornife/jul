// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build !importer

package main

import (
	"strings"
	"testing"
)

func TestCmdImportStubMessage(t *testing.T) {
	for _, argv := range [][]string{
		nil,
		{"unknown"},
		{"nginx", "x.conf"},
		{"nginx", "--not-a-flag"},
	} {
		code, _, errOut := capture(t, func() int {
			return cmdImport(argv)
		})
		if code != 1 {
			t.Errorf("cmdImport(%v) stub exit = %d, want 1", argv, code)
		}
		if !strings.Contains(errOut, "importer tag") {
			t.Errorf("cmdImport(%v) expected stub to mention importer tag:\n%s", argv, errOut)
		}
	}
	for _, argv := range [][]string{
		{"--help"},
		{"nginx", "--help"},
	} {
		code, out, errOut := capture(t, func() int {
			return cmdImport(argv)
		})
		if code != 0 || errOut != "" || !strings.Contains(out, "Requires build tag \"importer\"") {
			t.Errorf("cmdImport(%v) help: code=%d stderr=%q out=%q", argv, code, errOut, out)
		}
	}
}
