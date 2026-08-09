package main

import "runtime/debug"

// buildDeps reads the module versions the toolchain embedded in this binary.
// Reading them from build info rather than from go.mod means env.json records
// what was actually linked, not what a file claimed.
func buildDeps() []*debug.Module {
	bi, ok := debug.ReadBuildInfo()
	if !ok {
		return nil
	}
	return bi.Deps
}
