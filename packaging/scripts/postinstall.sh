#!/bin/sh

if [ -d /run/systemd/system ] && command -v systemctl >/dev/null 2>&1; then
    systemctl daemon-reload
    systemctl enable process_exporter.service
    systemctl restart process_exporter.service
fi
