#!/bin/sh
# Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
# SPDX-License-Identifier: agpl

set -eu
[ "$#" = 3 ] || { echo "usage: $0 headers-file name value" >&2; exit 2; }
[ "$(tr -d '\r' < "$1" | grep -ic "^$2:")" = 1 ] &&
    tr -d '\r' < "$1" | grep -iFxq "$2: $3"
