#!/bin/sh
# Release builds must include signed update archives, manifests, and Linux packages.
set +x
exec /bin/sh "$(dirname "$0")/build-release-common.sh" linux "$@"
