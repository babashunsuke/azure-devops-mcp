#!/bin/sh
# Build only from an explicit file list; never read local config or credentials.
set -eu
umask 022

usage() {
    cat <<'EOF'
Usage: sh scripts/build-deb.sh [--arch amd64|arm64] [--version VERSION] [--output DIR]

Defaults: native Debian architecture, development version derived from Git,
and ./dist. Requires Go, dpkg/dpkg-deb, and standard Linux coreutils; no sudo.
Example: sh scripts/build-deb.sh --arch amd64 --version 1.1.0-1
EOF
}

package_arch=
package_version=
package_output=dist
while [ "$#" -gt 0 ]; do
    case "$1" in
        --help|-h) usage; exit 0 ;;
        --arch|--version|--output)
            if [ "$#" -lt 2 ]; then usage >&2; exit 2; fi
            case "$1" in
                --arch) package_arch=$2 ;;
                --version) package_version=$2 ;;
                --output) package_output=$2 ;;
            esac
            shift 2
            ;;
        *) echo 'Unknown build option; use --help.' >&2; exit 2 ;;
    esac
done

package_repo=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
cd "$package_repo"
for package_tool in dpkg dpkg-deb install sed gzip sha256sum touch find; do
    if ! command -v "$package_tool" >/dev/null 2>&1; then
        echo "Required build tool is missing: $package_tool" >&2
        exit 1
    fi
done
package_go=${GO:-go}
if ! command -v "$package_go" >/dev/null 2>&1; then
    echo 'Go is required; set GO to the Go executable if needed.' >&2
    exit 1
fi
if [ -z "$package_arch" ]; then package_arch=$(dpkg --print-architecture); fi
case "$package_arch" in
    amd64|arm64) ;;
    *) echo 'Supported package architectures: amd64, arm64.' >&2; exit 2 ;;
esac

package_epoch=${SOURCE_DATE_EPOCH:-$(git log -1 --format=%ct 2>/dev/null || date +%s)}
case "$package_epoch" in ''|*[!0-9]*) echo 'SOURCE_DATE_EPOCH must be a Unix timestamp.' >&2; exit 2 ;; esac
export SOURCE_DATE_EPOCH="$package_epoch"
if [ -z "$package_version" ]; then
    package_revision=$(git rev-parse --short=12 HEAD 2>/dev/null || echo source)
    package_stamp=$(date -u -d "@$package_epoch" +%Y%m%d%H%M%S)
    package_version="0.0.0+git${package_stamp}.${package_revision}"
    if [ -n "$(git status --porcelain 2>/dev/null || true)" ]; then
        package_version="${package_version}.dirty"
    fi
    package_version="${package_version}-1"
fi
case "$package_version" in
    ''|*[!0-9A-Za-z.+~:-]*) echo 'Invalid Debian package version.' >&2; exit 2 ;;
esac
if ! dpkg --validate-version "$package_version"; then exit 2; fi
if [ -z "$package_output" ]; then echo 'Output directory must not be empty.' >&2; exit 2; fi
mkdir -p -- "$package_output"
package_output=$(CDPATH= cd -- "$package_output" && pwd)

package_tmp=$(mktemp -d "${TMPDIR:-/tmp}/azdo-deb.XXXXXX")
package_archive_tmp=
cleanup() {
    if [ -n "$package_archive_tmp" ]; then rm -f -- "$package_archive_tmp"; fi
    rm -rf -- "$package_tmp"
}
trap cleanup EXIT
trap 'exit 129' HUP
trap 'exit 130' INT
trap 'exit 143' TERM
package_root="$package_tmp/root"
install -d -m 0755 "$package_root/DEBIAN" "$package_root/usr/bin" \
    "$package_root/usr/lib/systemd/system" \
    "$package_root/usr/share/doc/azure-devops-mcp/docs" \
    "$package_root/etc/azure-devops-mcp"

for package_binary in azure-devops-mcp azdo-pat; do
    echo "Building linux/$package_arch: $package_binary"
    CGO_ENABLED=0 GOOS=linux GOARCH="$package_arch" "$package_go" build \
        -mod=readonly -trimpath -buildvcs=false \
        -ldflags "-s -w -X main.version=$package_version" \
        -o "$package_root/usr/bin/$package_binary" "./cmd/$package_binary"
    chmod 0755 "$package_root/usr/bin/$package_binary"
done

# pat.yaml contains no secret and is read by ExecStartPre=/usr/bin/azdo-pat
# doctor, which runs as User=azuredevops-mcp: 0640, group fixed in postinst.
install -m 0640 configs/pat.example.yaml "$package_root/etc/azure-devops-mcp/pat.yaml"
install -m 0600 deploy/systemd/azure-devops-mcp.env.example "$package_root/etc/azure-devops-mcp/azure-devops-mcp.env"
install -m 0644 configs/activation.example.yaml "$package_root/etc/azure-devops-mcp/activation.yaml"
for package_unit in azure-devops-mcp.service azdo-pat-check.service azdo-pat-check.timer; do
    sed -e 's@^WorkingDirectory=/opt/azure-devops-mcp$@WorkingDirectory=/var/lib/azure-devops-mcp@' \
        -e 's@/opt/azure-devops-mcp/azure-devops-mcp@/usr/bin/azure-devops-mcp@g' \
        -e 's@/opt/azure-devops-mcp/azdo-pat@/usr/bin/azdo-pat@g' \
        "deploy/systemd/$package_unit" > "$package_root/usr/lib/systemd/system/$package_unit"
done

for package_script in preinst postinst prerm postrm; do
    install -m 0755 "deploy/debian/$package_script" "$package_root/DEBIAN/$package_script"
done
install -m 0644 deploy/debian/conffiles "$package_root/DEBIAN/conffiles"
install -m 0644 deploy/debian/README.Debian "$package_root/usr/share/doc/azure-devops-mcp/README.Debian"
install -m 0644 LICENSE "$package_root/usr/share/doc/azure-devops-mcp/copyright"
install -m 0644 README.md "$package_root/usr/share/doc/azure-devops-mcp/README.md"
for package_doc in DESIGN.md DESIGN_2.md DESIGN_3.md PAT_OPERATIONS.md DEBIAN_PACKAGE.md; do
    # Installed operations refer to the packaged commands rather than /opt.
    sed -e 's@/opt/azure-devops-mcp/azure-devops-mcp@/usr/bin/azure-devops-mcp@g' \
        -e 's@/opt/azure-devops-mcp/azdo-pat@/usr/bin/azdo-pat@g' \
        "docs/$package_doc" > "$package_root/usr/share/doc/azure-devops-mcp/docs/$package_doc"
done

# Carry the license texts for the Go runtime and the modules actually linked
# into these binaries. Module source code and local module caches are excluded.
package_licenses="$package_root/usr/share/doc/azure-devops-mcp/licenses"
install -d -m 0755 "$package_licenses/go-stdlib"
package_goroot=$("$package_go" env GOROOT)
install -m 0644 "$package_goroot/LICENSE" "$package_licenses/go-stdlib/LICENSE"
printf 'Go standard library (%s): licenses/go-stdlib/LICENSE\n' \
    "$("$package_go" env GOVERSION)" > "$package_root/usr/share/doc/azure-devops-mcp/THIRD_PARTY_NOTICES"
CGO_ENABLED=0 GOOS=linux GOARCH="$package_arch" "$package_go" list -mod=readonly -deps \
    -f '{{if .Module}}{{if not .Module.Main}}{{.Module.Path}} {{.Module.Version}} {{.Module.Dir}}{{end}}{{end}}' \
    ./cmd/azure-devops-mcp ./cmd/azdo-pat > "$package_tmp/modules.unsorted"
LC_ALL=C sort -u "$package_tmp/modules.unsorted" > "$package_tmp/modules"
while read -r package_module package_module_version package_module_dir; do
    if [ -z "$package_module" ]; then continue; fi
    package_license_dest="$package_licenses/$package_module@$package_module_version"
    install -d -m 0755 "$package_license_dest"
    package_license_found=false
    for package_license_name in LICENSE LICENSE.md LICENSE.txt LICENCE LICENCE.md COPYING NOTICE NOTICE.txt PATENTS; do
        if [ -f "$package_module_dir/$package_license_name" ]; then
            install -m 0644 "$package_module_dir/$package_license_name" "$package_license_dest/$package_license_name"
            case "$package_license_name" in NOTICE|NOTICE.txt|PATENTS) ;; *) package_license_found=true ;; esac
        fi
    done
    if [ "$package_license_found" != true ]; then
        echo "Dependency license text not found: $package_module $package_module_version" >&2
        exit 1
    fi
    printf '%s %s: licenses/%s@%s/\n' "$package_module" "$package_module_version" \
        "$package_module" "$package_module_version" >> "$package_root/usr/share/doc/azure-devops-mcp/THIRD_PARTY_NOTICES"
done < "$package_tmp/modules"

package_size=$(du -sk "$package_root/usr" "$package_root/etc" | awk '{total += $1} END {print total}')
cat > "$package_root/DEBIAN/control" <<EOF
Package: azure-devops-mcp
Version: $package_version
Section: net
Priority: optional
Architecture: $package_arch
Maintainer: babashunsuke <babashunsuke@users.noreply.github.com>
Installed-Size: $package_size
Depends: adduser, ca-certificates, init-system-helpers (>= 1.54), systemd (>= 252)
Homepage: https://github.com/babashunsuke/azure-devops-mcp
Description: read-only Azure DevOps MCP server and encrypted PAT management
 Collect Work Items, comments, attachments and history for MCP clients.
 Includes azdo-pat, systemd service units and opt-in PAT activation.
 PAT registration requires a usable TPM2 and local host credential key.
 Services and timers are not started or enabled during installation.
EOF
package_date=$(LC_ALL=C date -u -R -d "@$package_epoch")
cat > "$package_tmp/changelog" <<EOF
azure-devops-mcp ($package_version) unstable; urgency=medium

  * Local binary package with MCP server, PAT management and systemd units.

 -- babashunsuke <babashunsuke@users.noreply.github.com>  $package_date
EOF
gzip -n -9 -c "$package_tmp/changelog" > "$package_root/usr/share/doc/azure-devops-mcp/changelog.Debian.gz"
(
    cd "$package_root"
    find usr etc -type f -print0 | LC_ALL=C sort -z | xargs -0 md5sum > DEBIAN/md5sums
)
find "$package_root" -exec touch -h -d "@$package_epoch" {} +
package_filename="azure-devops-mcp_${package_version}_${package_arch}.deb"
package_archive_tmp=$(mktemp "$package_output/.azdo-deb.XXXXXX")
dpkg-deb --root-owner-group --uniform-compression -Zxz -z6 --build "$package_root" "$package_archive_tmp"
chmod 0644 "$package_archive_tmp"
mv -f -- "$package_archive_tmp" "$package_output/$package_filename"
package_archive_tmp=
(
    cd "$package_output"
    sha256sum "$package_filename" > "$package_filename.sha256"
)
package_archive_tmp=$(mktemp "$package_output/.azdo-latest.XXXXXX")
printf '%s\n' "$package_filename" > "$package_archive_tmp"
chmod 0644 "$package_archive_tmp"
mv -f -- "$package_archive_tmp" "$package_output/.latest-deb-$package_arch"
package_archive_tmp=
echo "Created: $package_output/$package_filename"
