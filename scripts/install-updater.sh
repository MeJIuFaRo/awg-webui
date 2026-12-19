#!/bin/sh
# Install the optional, socket-activated AWG WebUI updater on the Docker host.
set -eu
[ "$(id -u)" -eq 0 ] || { echo "Run this installer as root." >&2; exit 1; }
[ "$#" -le 1 ] || { echo "Usage: $0 [compose-directory]" >&2; exit 1; }
base=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd -P)
project=$(CDPATH= cd -- "${1:-.}" && pwd -P)
case "$project" in
  /|*[!A-Za-z0-9_./-]*) echo "Use a dedicated absolute project path without spaces." >&2; exit 1 ;;
esac
test -x /usr/bin/python3
test -x /usr/bin/chgrp
test -x /usr/bin/docker
test -d /run/systemd/system
test -f "$base/panel_updater.py"
cd "$project"
/usr/bin/python3 -I -B - <<'PY'
import os
from pathlib import Path
import stat
import sys

if sys.version_info < (3, 10):
    raise SystemExit("Python 3.10 or later is required")
for p in (*Path.cwd().parents, Path.cwd(), Path('.env'), Path('docker-compose.yaml')):
    info = p.lstat()
    expected = stat.S_ISREG if p in (Path('.env'), Path('docker-compose.yaml')) else stat.S_ISDIR
    if not expected(info.st_mode) or info.st_uid != 0 or info.st_mode & 0o022:
        raise SystemExit(f"Unsafe owner, type or permissions: {p}")
PY
/usr/bin/docker compose --env-file .env -f docker-compose.yaml config --quiet
install -d -o root -g root -m 0755 /usr/local/lib/awg-webui /run/awg-webui-update
install -o root -g root -m 0644 "$base/panel_updater.py" /usr/local/lib/awg-webui/panel_updater.py
umask 022
cat >/etc/systemd/system/awg-webui-update.socket <<'UNIT'
[Unit]
Description=AWG WebUI release update socket

[Socket]
ListenStream=/run/awg-webui-update/control.sock
SocketUser=root
SocketGroup=root
SocketMode=0660
DirectoryMode=0755
# The numeric GID belongs to the web image and may have no entry on the host.
ExecStartPost=/usr/bin/chgrp 10001 /run/awg-webui-update/control.sock
Accept=yes
MaxConnections=4
RemoveOnStop=yes

[Install]
WantedBy=sockets.target
UNIT
cat >/etc/systemd/system/awg-webui-update@.service <<UNIT
[Unit]
Description=Apply a confirmed AWG WebUI release
After=docker.service

[Service]
Type=exec
WorkingDirectory=$project
ExecStart=/usr/bin/python3 -I -B /usr/local/lib/awg-webui/panel_updater.py
StandardInput=socket
StandardOutput=socket
StandardError=journal
RuntimeMaxSec=50min
UMask=0077
NoNewPrivileges=yes
PrivateTmp=yes
ProtectSystem=strict
ProtectKernelTunables=yes
ProtectKernelModules=yes
ProtectControlGroups=yes
RestrictAddressFamilies=AF_UNIX AF_INET AF_INET6 AF_NETLINK
ReadWritePaths=/run/awg-webui-update $project
UNIT
systemd-analyze verify /etc/systemd/system/awg-webui-update.socket /etc/systemd/system/awg-webui-update@.service
systemctl daemon-reload
systemctl enable awg-webui-update.socket
systemctl restart awg-webui-update.socket
systemctl is-active awg-webui-update.socket
