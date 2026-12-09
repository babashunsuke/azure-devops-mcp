#!/bin/sh
# Test a package in an ephemeral container; never install it on the host.
set -eu
if [ "$#" -lt 1 ] || [ "$#" -gt 2 ]; then
    echo 'Usage: sh scripts/test-deb-install.sh PACKAGE.deb [IMAGE]' >&2
    echo 'Default image: ubuntu:24.04. Also tested with debian:trixie-slim.' >&2
    exit 2
fi
test_repo=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
test_package_dir=$(CDPATH= cd -- "$(dirname -- "$1")" && pwd)
test_package="$test_package_dir/$(basename -- "$1")"
if [ ! -f "$test_package" ]; then echo 'Package file not found.' >&2; exit 2; fi
test_image=${2:-ubuntu:24.04}
test_arch=$(dpkg-deb --field "$test_package" Architecture)
case "$test_arch" in amd64|arm64) ;; *) echo 'Unsupported test architecture.' >&2; exit 2 ;; esac
docker run --rm --pull=always --platform "linux/$test_arch" \
    --env DEBIAN_FRONTEND=noninteractive --env AZDO_DEB_TEST_CONTAINER=1 \
    --env "AZDO_DEB_TEST_ARCH=$test_arch" \
    --mount "type=bind,src=$test_package,dst=/package.deb,readonly" \
    --mount "type=bind,src=$test_repo/deploy/debian/test-install.sh,dst=/test-install.sh,readonly" \
    "$test_image" sh -c '
        set -e
        test "$(dpkg --print-architecture)" = "$AZDO_DEB_TEST_ARCH"
        apt-get update -qq
        apt-get install -y --no-install-recommends adduser ca-certificates init-system-helpers systemd
        sh /test-install.sh /package.deb
    '
