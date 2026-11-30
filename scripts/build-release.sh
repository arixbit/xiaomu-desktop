#!/bin/sh
# Release builds must include signed update archives and manifests for both macOS architectures.
# By default, the script also stages the frozen 2 KB v0.9.8 universal bridge manifest
# (scripts/update-darwin-universal-bridge.json) into <out>/darwin-universal/update-darwin-universal.json
# so legacy v0.3.0-v0.9.7 Universal users always two-hop upgrade (0.9.7 -> 0.9.8 -> latest
# single-arch) without hitting 404 or rebuilding a 47 MB Universal tarball.
# Pass --with-universal-bridge only if you explicitly need to build a fresh Universal tarball
# and manifest for the current version.
set +x
exec /bin/sh "$(dirname "$0")/build-release-common.sh" darwin "$@"
