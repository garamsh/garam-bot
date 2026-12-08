#!/bin/sh
# A removal forgets who was admitted: a later account may be given the same uid.
set -eu

rm -rf /etc/garam-bot/admit.d
rmdir /etc/garam-bot/bindings /etc/garam-bot 2>/dev/null || true

if [ -d /run/systemd/system ]; then
	systemctl daemon-reload
fi
