#!/bin/sh
set -eu

# A purge, or rpm's final removal, which passes 0, forgets who was admitted: a later account may be
# given the same uid.
case "${1:-}" in
purge | 0) rm -rf /etc/garam-bot/admit.d ;;
esac

if [ -d /run/systemd/system ]; then
	systemctl daemon-reload
fi
