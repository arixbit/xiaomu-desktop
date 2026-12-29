#!/bin/sh
set +x
set -eu

cd "$(dirname "$0")/.."

command -v python3 >/dev/null 2>&1 || {
  printf '%s\n' '需要 python3 来读取 mygo.json 并检查发布产物。' >&2
  exit 1
}

exec python3 -B scripts/release.py build-platform "$@"
