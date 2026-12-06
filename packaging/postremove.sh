#!/bin/sh
set -eu

# A purge forgets who was admitted: a later account may be given the same uid.
if [ "${1:-}" = purge ]; then
	rm -rf /etc/garam-bot/admit.d
fi

if [ -d /run/systemd/system ]; then
	systemctl daemon-reload
fi
