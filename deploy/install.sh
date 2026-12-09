#!/bin/sh
# Install files only. Does not register a PAT, start services or enable timers.
set -eu
if [ "$(id -u)" != 0 ]; then
    echo 'Run this installer as root.' >&2
    exit 1
fi
repo_dir=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
for binary in azure-devops-mcp azdo-pat; do
    if [ ! -x "$repo_dir/bin/$binary" ]; then
        echo 'Run make build before installing.' >&2
        exit 1
    fi
done
credential_path=/etc/credstore.encrypted/azure-devops-pat.cred
credential_target=/var/lib/azure-devops-mcp/pat/current/pat.cred
if [ -e "$credential_path" ] || [ -L "$credential_path" ]; then
    if [ "$(readlink "$credential_path" || true)" != "$credential_target" ]; then
        echo 'Existing credential file found; migrate it manually before installing.' >&2
        exit 1
    fi
fi
command -v systemd-creds >/dev/null
command -v systemd-ask-password >/dev/null
if ! id azuredevops-mcp >/dev/null 2>&1; then
    useradd --system --no-create-home --shell /usr/sbin/nologin azuredevops-mcp
fi
install -d -m 0755 -o root -g root /opt/azure-devops-mcp /etc/azure-devops-mcp /var/lib/azure-devops-mcp /var/lib/azure-devops-mcp/pat
install -d -m 0700 -o root -g root /etc/credstore.encrypted
install -m 0755 "$repo_dir/bin/azure-devops-mcp" "$repo_dir/bin/azdo-pat" /opt/azure-devops-mcp/
if [ ! -e /etc/azure-devops-mcp/pat.yaml ]; then
    install -m 0600 -o root -g root "$repo_dir/configs/pat.example.yaml" /etc/azure-devops-mcp/pat.yaml
fi
if [ ! -e /etc/azure-devops-mcp/activation.yaml ]; then
    install -m 0644 -o root -g root "$repo_dir/configs/activation.example.yaml" /etc/azure-devops-mcp/activation.yaml
fi
if [ ! -e /etc/azure-devops-mcp/azure-devops-mcp.env ]; then
    install -m 0600 -o root -g root "$repo_dir/deploy/systemd/azure-devops-mcp.env.example" /etc/azure-devops-mcp/azure-devops-mcp.env
fi
if [ ! -L "$credential_path" ]; then
    ln -s "$credential_target" "$credential_path"
fi
install -m 0644 "$repo_dir/deploy/systemd/azure-devops-mcp.service" "$repo_dir/deploy/systemd/azdo-pat-check.service" "$repo_dir/deploy/systemd/azdo-pat-check.timer" /etc/systemd/system/
systemctl daemon-reload
echo 'Installed. Edit configuration, remove legacy AZURE_DEVOPS_PAT, then register a PAT.'
echo 'No services or timers were started or enabled. See docs/PAT_OPERATIONS.md.'
