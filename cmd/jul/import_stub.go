// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build !importer

package main

import "fmt"

// cmdImport is the stub used when the binary is built without the importer tag.
// Explicit help requests still render the full `import` / `import nginx` pages
// and exit 0; valued help negations (--help=false) exit 2; all non-help
// invocations preserve exit code 1 with the rebuild hint.
func cmdImport(args []string) int {
	if len(args) > 0 && args[0] == "nginx" {
		fs, _ := newImportNginxFlagSet()
		if helpReq, helpErr := scanArgsForHelp(fs, args[1:]); helpErr != nil {
			fmt.Fprintln(stderr, helpErr)
			fmt.Fprintln(stderr, "Run 'jul help import nginx' for usage.")
			return 2
		} else if helpReq {
			renderHelpTopic(stdout, "import nginx")
			return 0
		}
	} else if len(args) > 0 {
		if helpReq, helpErr := scanArgsForHelp(nil, args); helpErr != nil {
			fmt.Fprintln(stderr, helpErr)
			fmt.Fprintln(stderr, "Run 'jul help import' for usage.")
			return 2
		} else if helpReq {
			renderHelpTopic(stdout, "import")
			return 0
		}
	}
	fmt.Fprintln(stderr, "error: `jul import` requires a build with the importer tag (rebuild with -tags importer)")
	return 1
}
