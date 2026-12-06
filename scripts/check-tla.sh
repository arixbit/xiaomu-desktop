#!/bin/sh
set -eu

if [ "$#" -ne 1 ] || [ ! -f "$1" ]; then
    echo 'Usage: scripts/check-tla.sh /path/to/tla2tools.jar' >&2
    exit 2
fi

jar_dir=$(cd "$(dirname "$1")" && pwd)
jar="$jar_dir/$(basename "$1")"
repo=$(cd "$(dirname "$0")/.." && pwd)
scratch=$(mktemp -d)
trap 'rm -rf "$scratch"' EXIT
trap 'exit 1' HUP INT TERM

cp "$repo"/docs/tla/*.tla "$repo"/docs/tla/*.cfg "$scratch/"
cd "$scratch"
for config in *.cfg; do
    name=${config%.cfg}
    printf '\n%s\n' "$name"
    "${JAVA:-java}" -Xmx768m -XX:+UseParallelGC -Djava.rmi.server.hostname=127.0.0.1 \
        -cp "$jar" tlc2.TLC -fp 0 -workers 1 -metadir "$scratch/$name-states" \
        -config "$config" "$name.tla"
done
