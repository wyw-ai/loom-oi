#!/bin/sh
set -eu
cd "$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)"
GOWORK=off go run ./cmd/package -os linux "$@"
