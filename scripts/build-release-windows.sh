#!/bin/sh
# Release builds must include a signed update archive and manifest.
set +x
exec /bin/sh "$(dirname "$0")/build-release-common.sh" windows "$@"
