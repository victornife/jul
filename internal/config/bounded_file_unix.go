// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build unix

package config

import "syscall"

// Avoid blocking on a FIFO swapped in between the stat and open.
const regularFileOpenFlags = syscall.O_NONBLOCK
