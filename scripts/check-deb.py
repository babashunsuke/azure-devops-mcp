#!/usr/bin/env python3
"""Inspect built packages without installing them or running maintainer scripts."""
import hashlib
import io
import platform
from pathlib import Path, PurePosixPath
import re
import struct
import subprocess
import sys
import tarfile
import tempfile


CONFIG_MODES = {
    "etc/azure-devops-mcp/activation.yaml": 0o644,
    "etc/azure-devops-mcp/azure-devops-mcp.env": 0o600,
    # pat.yaml holds no secret and is read by ExecStartPre as the service user.
    # postinst narrows the group to azuredevops-mcp and keeps mode 0640.
    "etc/azure-devops-mcp/pat.yaml": 0o640,
}
UNITS = {"azure-devops-mcp.service", "azdo-pat-check.service", "azdo-pat-check.timer"}
DOCS = {"DESIGN.md", "DESIGN_2.md", "DESIGN_3.md", "PAT_OPERATIONS.md", "DEBIAN_PACKAGE.md"}
EXPECTED = set(CONFIG_MODES) | {
    "usr/bin/azure-devops-mcp", "usr/bin/azdo-pat",
    "usr/share/doc/azure-devops-mcp/README.md",
    "usr/share/doc/azure-devops-mcp/README.Debian",
    "usr/share/doc/azure-devops-mcp/copyright",
    "usr/share/doc/azure-devops-mcp/changelog.Debian.gz",
    "usr/share/doc/azure-devops-mcp/THIRD_PARTY_NOTICES",
} | {f"usr/lib/systemd/system/{unit}" for unit in UNITS} | {
    f"usr/share/doc/azure-devops-mcp/docs/{doc}" for doc in DOCS
}


def check(condition, message):
    if not condition:
        raise ValueError(message)


def tar_members(package, option):
    data = subprocess.check_output(["dpkg-deb", option, str(package)])
    with tarfile.open(fileobj=io.BytesIO(data), mode="r:") as archive:
        result = {}
        for member in archive.getmembers():
            name = str(PurePosixPath(member.name))
            check(not name.startswith("/") and ".." not in PurePosixPath(name).parts,
                  "unsafe archive path")
            check(member.uid == 0 and member.gid == 0, f"non-root archive owner: {name}")
            if member.isdir():
                continue
            check(member.isfile(), f"unexpected link or special file: {name}")
            check(name not in result, f"duplicate archive member: {name}")
            result[name] = (member, archive.extractfile(member).read())
        return result


def inspect(package):
    package = package.resolve(strict=True)
    name, version, arch = [subprocess.check_output(
        ["dpkg-deb", "--field", str(package), key], text=True).strip()
        for key in ("Package", "Version", "Architecture")]
    check(name == "azure-devops-mcp", "unexpected package name")
    check(arch in ("amd64", "arm64"), "unsupported package architecture")
    files = tar_members(package, "--fsys-tarfile")
    control = tar_members(package, "--ctrl-tarfile")
    license_prefix = "usr/share/doc/azure-devops-mcp/licenses/"
    licenses = {filename for filename in files if filename.startswith(license_prefix)}
    check(set(files) - licenses == EXPECTED,
          f"package file list differs: {(set(files) - licenses) ^ EXPECTED}")
    check(license_prefix + "go-stdlib/LICENSE" in licenses, "Go license is missing")
    allowed_notices = {"LICENSE", "LICENSE.md", "LICENSE.txt", "LICENCE", "LICENCE.md",
                       "COPYING", "NOTICE", "NOTICE.txt", "PATENTS"}
    for filename in licenses:
        check(PurePosixPath(filename).name in allowed_notices and files[filename][0].mode == 0o644,
              f"unexpected file in license directory: {filename}")
    for filename, mode in CONFIG_MODES.items():
        check(files[filename][0].mode == mode, f"incorrect configuration permissions: {filename}")
    conffiles = set(control["conffiles"][1].decode().splitlines())
    check(conffiles == {"/" + path for path in CONFIG_MODES}, "conffile registration mismatch")
    check(b"enabled: false" in files["etc/azure-devops-mcp/activation.yaml"][1],
          "activation enabled by default")
    for filename in ("usr/bin/azure-devops-mcp", "usr/bin/azdo-pat"):
        member, data = files[filename]
        check(member.mode == 0o755 and data[:6] == b"\x7fELF\x02\x01", "invalid executable")
        check(struct.unpack_from("<H", data, 18)[0] == {"amd64": 62, "arm64": 183}[arch],
              "ELF architecture differs from package Architecture")
    for unit in UNITS:
        content = files[f"usr/lib/systemd/system/{unit}"][1].decode()
        check("/opt/azure-devops-mcp" not in content, "unit still points to manual-install path")
        if unit.endswith(".service"):
            check("ExecStart=/usr/bin/" in content, "invalid packaged unit executable")
    for line in control["md5sums"][1].decode().splitlines():
        digest, filename = line.split(None, 1)
        check(hashlib.md5(files[filename][1]).hexdigest() == digest, "package md5 mismatch")
    with tempfile.TemporaryDirectory(prefix="azdo-deb-check-") as temporary:
        for script in ("preinst", "postinst", "prerm", "postrm"):
            member, data = control[script]
            check(member.mode == 0o755 and data.startswith(b"#!/bin/sh\n"), "invalid maintainer script")
            path = Path(temporary) / script
            path.write_bytes(data)
            subprocess.run(["sh", "-n", str(path)], check=True)
        postinst = control["postinst"][1].decode()
        check(not re.search(r"^\s*(?:systemctl|deb-systemd-invoke|deb-systemd-helper)\s+"
                            r"(?:start|enable|restart|try-restart)\b", postinst, re.M),
              "postinst starts or enables a service")
        native = {"x86_64": "amd64", "aarch64": "arm64"}.get(platform.machine())
        if native == arch:
            binary = Path(temporary) / "azure-devops-mcp"
            binary.write_bytes(files["usr/bin/azure-devops-mcp"][1])
            binary.chmod(0o755)
            actual = subprocess.check_output([str(binary), "-version"], text=True).strip()
            check(actual == f"azure-devops-mcp {version}", "binary version differs from package version")
    checksum = package.with_name(package.name + ".sha256").read_text().strip()
    check(checksum == f"{hashlib.sha256(package.read_bytes()).hexdigest()}  {package.name}",
          "SHA256 sidecar mismatch")
    print(f"OK: {package.name} (metadata, ownership, permissions, ELF, conffiles, scripts, checksums)")


if __name__ == "__main__":
    if len(sys.argv) < 2:
        sys.exit("Usage: python3 scripts/check-deb.py PACKAGE.deb ... | --latest DIST_DIR")
    try:
        if sys.argv[1] == "--latest":
            check(len(sys.argv) == 3, "--latest requires a package output directory")
            packages = []
            for arch in ("amd64", "arm64"):
                directory = Path(sys.argv[2])
                filename = (directory / f".latest-deb-{arch}").read_text().strip()
                check(filename == Path(filename).name and filename.startswith("azure-devops-mcp_")
                      and filename.endswith(f"_{arch}.deb"), "invalid latest-build record")
                packages.append(directory / filename)
        else:
            packages = [Path(argument) for argument in sys.argv[1:]]
        for package in packages:
            inspect(package)
    except (OSError, ValueError, KeyError, subprocess.CalledProcessError) as error:
        sys.exit(f"Package check failed: {error}")
