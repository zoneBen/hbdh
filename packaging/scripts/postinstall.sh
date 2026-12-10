#!/bin/sh
# Prepare writable directories and start the service.
set -e

install -d -m 0750 /opt/apps/hbdh
install -d -o hbdh -g hbdh -m 0750 /opt/apps/hbdh/config
install -d -o hbdh -g hbdh -m 0750 /opt/apps/hbdh/logs
install -d -o hbdh -g hbdh -m 0750 /opt/apps/hbdh/data

if command -v systemctl >/dev/null 2>&1; then
    systemctl daemon-reload >/dev/null 2>&1 || true
    systemctl enable hbdh.service >/dev/null 2>&1 || true
    systemctl restart hbdh.service >/dev/null 2>&1 || systemctl start hbdh.service >/dev/null 2>&1 || true
fi

exit 0
