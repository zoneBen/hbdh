#!/bin/sh
# Create the unprivileged service account before files are laid down.
set -e

if ! getent group hbdh >/dev/null 2>&1; then
    groupadd --system hbdh 2>/dev/null || true
fi
if ! getent passwd hbdh >/dev/null 2>&1; then
    useradd --system --gid hbdh --home-dir /opt/apps/hbdh --shell /sbin/nologin hbdh 2>/dev/null || true
fi

exit 0
