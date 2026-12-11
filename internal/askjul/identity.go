// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build askjul

package askjul

import (
	"runtime"
	"runtime/debug"

	"jul/internal/buildcaps"
	"jul/internal/buildmeta"
)

func currentBuildIdentity() buildIdentity {
	identity := buildIdentity{
		Product:      "Jul.IA",
		Version:      buildmeta.Version,
		Commit:       "unknown",
		OS:           runtime.GOOS,
		Arch:         runtime.GOARCH,
		Capabilities: make(map[string]bool),
	}
	for _, flag := range buildcaps.Compiled().Named() {
		identity.Capabilities[flag.Name] = flag.Enabled
	}
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, setting := range info.Settings {
			switch setting.Key {
			case "vcs.revision":
				if setting.Value != "" {
					identity.Commit = setting.Value
				}
			case "vcs.modified":
				identity.Dirty = setting.Value == "true"
			}
		}
	}
	return identity
}
