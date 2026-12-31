#!/bin/sh
# Cross-compile the Go binaries for amd64, arm64 and armv7.
# Usage: go/build.sh [output-dir]   (default: go/dist)
set -eu

cd "$(dirname "$0")"
out=${1:-dist}
version=$(sed -n 's/^  "version": "\([^"]*\)".*/\1/p' ../package.json)

for target in amd64 arm64 armv7; do
	arch=$target
	arm=
	if [ "$target" = armv7 ]; then
		arch=arm
		arm=7
	fi
	for cmd in pository pository-mcp pository-backfill; do
		echo "linux/$target $cmd"
		CGO_ENABLED=0 GOOS=linux GOARCH=$arch GOARM=$arm go build -trimpath \
			-ldflags "-s -w -X github.com/rsxdalv/pository/go/internal/server.Version=$version" \
			-o "$out/linux-$target/$cmd" "./cmd/$cmd"
	done
done
