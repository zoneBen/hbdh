#!/bin/sh
# Installer for the portable Linux tarball.
set -eu

PREFIX=/usr/local
APPDIR=/opt/apps/hbdh
SOURCE_DIR=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)

if [ "$(id -u)" -ne 0 ]; then
    echo "请使用 root 权限运行：sudo $0" >&2
    exit 1
fi

if ! command -v systemctl >/dev/null 2>&1; then
    echo "未检测到 systemd；请手动启动 $PREFIX/bin/hbdh --home $APPDIR" >&2
fi

if ! getent group hbdh >/dev/null 2>&1; then
    groupadd --system hbdh 2>/dev/null || true
fi
if ! getent passwd hbdh >/dev/null 2>&1; then
    useradd --system --gid hbdh --home-dir "$APPDIR" --shell /sbin/nologin hbdh 2>/dev/null || true
fi

install -m 0755 "$SOURCE_DIR/hbdh" "$PREFIX/bin/hbdh"
install -m 0755 "$SOURCE_DIR/hbdh-sim" "$PREFIX/bin/hbdh-sim"
install -d -o hbdh -g hbdh -m 0750 "$APPDIR" "$APPDIR/config" "$APPDIR/logs" "$APPDIR/data"
install -m 0644 "$SOURCE_DIR/hbdh.service" /lib/systemd/system/hbdh.service

if command -v systemctl >/dev/null 2>&1; then
    systemctl daemon-reload
    systemctl enable hbdh.service
    systemctl restart hbdh.service || systemctl start hbdh.service
fi

echo "HBDH 已安装。"
echo "管理页面: http://<设备IP>:8600/"
echo "默认用户名: admin    默认密码: dtct+123"
echo "请登录后立即修改密码。"
echo "配置目录: $APPDIR/config    日志目录: $APPDIR/logs"
