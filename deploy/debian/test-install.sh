#!/bin/sh
# This file modifies system paths and must only run inside the test container.
set -eu
if [ "${AZDO_DEB_TEST_CONTAINER:-}" != 1 ] || [ ! -f /.dockerenv ] || [ "$(id -u)" != 0 ]; then
    echo 'Refusing to run outside the isolated package-test container.' >&2
    exit 2
fi
test_package=$1
test_name=$(dpkg-deb --field "$test_package" Package)
test_version=$(dpkg-deb --field "$test_package" Version)
test_arch=$(dpkg-deb --field "$test_package" Architecture)
if [ "$test_name" != azure-devops-mcp ] || [ "$test_arch" != "$(dpkg --print-architecture)" ]; then
    echo 'Package name or native test architecture differs.' >&2
    exit 2
fi
test_work=$(mktemp -d /tmp/azdo-install-test.XXXXXX)
trap 'rm -rf -- "$test_work"' EXIT

assert_not_enabled() {
    for test_link in \
        /etc/systemd/system/multi-user.target.wants/azure-devops-mcp.service \
        /etc/systemd/system/timers.target.wants/azdo-pat-check.timer; do
        if [ -e "$test_link" ] || [ -L "$test_link" ]; then
            echo 'Package unexpectedly enabled a service or timer.' >&2
            exit 1
        fi
    done
}

# Refuse an un-migrated manual installation before changing its configuration.
install -d /etc/systemd/system
printf '[Service]\nExecStart=/opt/azure-devops-mcp/azure-devops-mcp\n' > /etc/systemd/system/azure-devops-mcp.service
if dpkg --unpack "$test_package" > "$test_work/conflict.log" 2>&1; then
    echo 'Manual-install conflict was not detected.' >&2
    exit 1
fi
grep -q 'Manual-install unit found' "$test_work/conflict.log"
grep -q '/opt/azure-devops-mcp/' /etc/systemd/system/azure-devops-mcp.service
rm /etc/systemd/system/azure-devops-mcp.service

dpkg --install "$test_package"
test "$(dpkg-query -W -f='${Status}' azure-devops-mcp)" = 'install ok installed'
test "$(azure-devops-mcp -version)" = "azure-devops-mcp $test_version"
if azdo-pat > "$test_work/usage.log" 2>&1; then
    echo 'azdo-pat unexpectedly accepted an empty command.' >&2
    exit 1
fi
grep -q 'usage: azdo-pat' "$test_work/usage.log"
getent passwd azuredevops-mcp >/dev/null
getent group azuredevops-mcp >/dev/null
test "$(stat -c %a /etc/azure-devops-mcp/pat.yaml)" = 600
test "$(stat -c %a /etc/azure-devops-mcp/azure-devops-mcp.env)" = 600
test "$(stat -c %a /etc/azure-devops-mcp/activation.yaml)" = 644
grep -q '^enabled: false$' /etc/azure-devops-mcp/activation.yaml
grep -q '^ExecStart=/usr/bin/azure-devops-mcp$' /usr/lib/systemd/system/azure-devops-mcp.service
test "$(readlink /etc/credstore.encrypted/azure-devops-pat.cred)" = /var/lib/azure-devops-mcp/pat/current/pat.cred
assert_not_enabled

# Create clearly fake local data. No TPM or Azure DevOps operation is invoked.
test_generation=00000000000000000000000000000001
install -d -m 0755 "/var/lib/azure-devops-mcp/pat/$test_generation"
install -d -m 0700 /var/lib/azure-devops-mcp/pat/private
printf 'fixture-encrypted-data' > "/var/lib/azure-devops-mcp/pat/$test_generation/pat.cred"
printf 'fixture-journal' > /var/lib/azure-devops-mcp/pat/private/activation.json
ln -s "$test_generation" /var/lib/azure-devops-mcp/pat/current
for test_config in activation.yaml azure-devops-mcp.env pat.yaml; do
    printf '\n# operator configuration must survive upgrade\n' >> "/etc/azure-devops-mcp/$test_config"
done
sha256sum /etc/azure-devops-mcp/activation.yaml \
    /etc/azure-devops-mcp/azure-devops-mcp.env /etc/azure-devops-mcp/pat.yaml \
    "/var/lib/azure-devops-mcp/pat/$test_generation/pat.cred" \
    /var/lib/azure-devops-mcp/pat/private/activation.json > "$test_work/retained.sha256"

# Build an upgrade fixture with a changed upstream conffile, exercising dpkg's
# real conffile conflict handling. It is never a distributable build artifact.
dpkg-deb --raw-extract "$test_package" "$test_work/upgrade"
test_upgrade_version="${test_version}+packagingtest.1"
sed -i "s/^Version: .*/Version: $test_upgrade_version/" "$test_work/upgrade/DEBIAN/control"
printf '\n# upgraded distribution default\n' >> "$test_work/upgrade/etc/azure-devops-mcp/activation.yaml"
(
    cd "$test_work/upgrade"
    find usr etc -type f -print0 | LC_ALL=C sort -z | xargs -0 md5sum > DEBIAN/md5sums
)
dpkg-deb --root-owner-group --build "$test_work/upgrade" "$test_work/upgrade.deb"
dpkg --force-confold --install "$test_work/upgrade.deb"
test "$(dpkg-query -W -f='${Version}' azure-devops-mcp)" = "$test_upgrade_version"
sha256sum -c "$test_work/retained.sha256"
assert_not_enabled

# Re-running configure is safe, and does not start or enable anything.
DPKG_MAINTSCRIPT_PACKAGE=azure-devops-mcp \
    sh /var/lib/dpkg/info/azure-devops-mcp.postinst configure "$test_upgrade_version"
sha256sum -c "$test_work/retained.sha256"
assert_not_enabled

# Explicit user enablement is retained during package upgrades, then cleaned
# up on purge by deb-systemd-helper. No service is actually started here.
systemctl enable azure-devops-mcp.service azdo-pat-check.timer
dpkg --force-confold --install "$test_work/upgrade.deb"
test -L /etc/systemd/system/multi-user.target.wants/azure-devops-mcp.service
test -L /etc/systemd/system/timers.target.wants/azdo-pat-check.timer
dpkg --remove azure-devops-mcp
test ! -e /usr/bin/azure-devops-mcp
test ! -e /usr/bin/azdo-pat
sha256sum -c "$test_work/retained.sha256"
test -L /etc/credstore.encrypted/azure-devops-pat.cred
dpkg --purge azure-devops-mcp
test ! -e /etc/azure-devops-mcp/pat.yaml
test ! -e /etc/azure-devops-mcp/azure-devops-mcp.env
test ! -e /etc/azure-devops-mcp/activation.yaml
test ! -L /etc/credstore.encrypted/azure-devops-pat.cred
assert_not_enabled
test "$(cat "/var/lib/azure-devops-mcp/pat/$test_generation/pat.cred")" = fixture-encrypted-data
test "$(cat /var/lib/azure-devops-mcp/pat/private/activation.json)" = fixture-journal
getent passwd azuredevops-mcp >/dev/null

# A custom credential file must never be overwritten or removed by purge.
printf 'fixture-custom-credential' > /etc/credstore.encrypted/azure-devops-pat.cred
dpkg --install "$test_package"
test "$(cat /etc/credstore.encrypted/azure-devops-pat.cred)" = fixture-custom-credential
dpkg --purge azure-devops-mcp
test "$(cat /etc/credstore.encrypted/azure-devops-pat.cred)" = fixture-custom-credential
echo 'PASS: install, conffile upgrade, configure replay, enablement retention, remove, purge, credential retention and manual-install conflict'
