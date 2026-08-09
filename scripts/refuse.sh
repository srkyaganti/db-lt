#!/usr/bin/env bash
# Refuse a target that is contractually defined but not yet implemented.
#
# This exists so an unimplemented stage fails loudly instead of succeeding
# silently. A `make bench` that prints nothing and exits 0 is how a repo ends up
# with an empty results/ directory that looks like a completed run.
set -euo pipefail
target="$1"; shift
{
	echo "make ${target}: refused — not implemented yet."
	for line in "$@"; do echo "  ${line}"; done
} >&2
exit 2
