// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package main

import (
	"flag"
	"fmt"
	"jul/internal/versionid"
)

func newVersionKeyInitFlagSet() (*flag.FlagSet, *string) {
	fs := flag.NewFlagSet("version-key init", flag.ContinueOnError)
	path := fs.String("file", "", "protected effective-version key file (or JUL_EFFECTIVE_VERSION_KEY_FILE)")
	return fs, path
}

func cmdVersionKey(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "usage: jul version-key init [--file PATH]")
		return 2
	}
	if args[0] == "init" {
		fs, path := newVersionKeyInitFlagSet()
		if code, ok := parseCommandFlags(fs, "version-key init", args[1:]); !ok {
			return code
		}
		if fs.NArg() != 0 {
			fmt.Fprintln(stderr, "version-key init accepts no positional arguments")
			return 2
		}
		if *path == "" {
			p, err := versionid.DefaultPath()
			if err != nil {
				fmt.Fprintln(stderr, err)
				return 1
			}
			*path = p
		}
		if _, err := versionid.Init(*path); err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		fmt.Fprintf(stdout, "Effective version key ready at %q. Preserve this protected file in backups.\n", *path)
		return 0
	}
	if helpReq, helpErr := scanArgsForHelp(nil, args); helpErr != nil {
		fmt.Fprintln(stderr, helpErr)
		fmt.Fprintln(stderr, "Run 'jul help version-key' for usage.")
		return 2
	} else if helpReq {
		renderHelpTopic(stdout, "version-key")
		return 0
	}
	fmt.Fprintln(stderr, "usage: jul version-key init [--file PATH]")
	return 2
}
