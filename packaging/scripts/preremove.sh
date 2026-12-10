#!/bin/sh

if [ -d /run/systemd/system ] && command -v systemctl >/dev/null 2>&1; then
    systemctl stop process_exporter.service
    systemctl disable process_exporter.service
fi
