#!/usr/bin/env bash
# Build, vet, formatting, and generated-file freshness.
#
# A benchmark repo that does not pass vet has lost the argument before anyone
# reads a number, so none of these are advisory.
set -euo pipefail

cd "$(dirname "$0")/.."

echo '==> go build'
go build ./...

echo '==> go vet'
go vet ./...

echo '==> gofmt'
unformatted=$(gofmt -l $(git ls-files '*.go'))
if [ -n "$unformatted" ]; then
	echo 'gofmt needed:' >&2
	echo "$unformatted" >&2
	exit 1
fi

echo '==> generated files up to date'
go run ./cmd/schemagen -in internal/domain/enums.yaml -root . -check
