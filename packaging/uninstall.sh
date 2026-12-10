#!/bin/sh
# Uninstaller for the portable Linux tarball.
set -eu

PURGE=0
if [ "${1:-}" = "--purge" ]; then
    PURGE=1
fi

if [ "$(id -u)" -ne 0 ]; then
    echo "请使用 root 权限运行：sudo $0 $*" >&2
    exit 1
fi

if command -v systemctl >/dev/null 2>&1; then
    systemctl disable --now hbdh.service >/dev/null 2>&1 || true
fi

rm -f /lib/systemd/system/hbdh.service
rm -f /usr/local/bin/hbdh /usr/local/bin/hbdh-sim

if command -v systemctl >/dev/null 2>&1; then
    systemctl daemon-reload >/dev/null 2>&1 || true
fi

if [ "$PURGE" -eq 1 ]; then
    rm -rf /opt/apps/hbdh
    userdel hbdh >/dev/null 2>&1 || true
    groupdel hbdh >/dev/null 2>&1 || true
    echo "已卸载并删除 /opt/apps/hbdh。"
else
    echo "已卸载。配置、日志与数据保留在 /opt/apps/hbdh（使用 --purge 可一并删除）。"
fi
