#!/bin/sh
# Stop the service before the package files are removed.
set -e

if command -v systemctl >/dev/null 2>&1; then
    systemctl stop hbdh.service >/dev/null 2>&1 || true
    systemctl disable hbdh.service >/dev/null 2>&1 || true
fi

exit 0
