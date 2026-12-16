// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build !askjul

package main

import (
	"bytes"
	"strings"
	"testing"

	"jul/internal/adminapi"
)

func TestAskJulDisabledBuildReportsCapabilityAndPreservesNormalHelp(t *testing.T) {
	var out, errOut bytes.Buffer
	oldOut, oldErr := stdout, stderr
	t.Cleanup(func() {
		stdout, stderr = oldOut, oldErr
	})
	stdout, stderr = &out, &errOut
	if code := cmdAskJul(nil); code != 1 || !strings.Contains(errOut.String(), "not available in this build") {
		t.Fatalf("disabled command = %d, stderr=%s", code, errOut.String())
	}
	out.Reset()
	errOut.Reset()
	if code := runAskJulFinding(adminapi.Diagnosis{}, ""); code != 1 || !strings.Contains(errOut.String(), "diagnosis is complete") {
		t.Fatalf("disabled finding handoff = %d, stderr=%s", code, errOut.String())
	}
	errOut.Reset()
	if handled, code := dispatchSubcommand([]string{"help"}); handled || code != 0 {
		t.Fatalf("ordinary help dispatch = handled %v, code %d", handled, code)
	}
}
