#!/usr/bin/env bash
set -euo pipefail
umask 077
exec bun "$(dirname "$0")/src/service.ts" "$@"
