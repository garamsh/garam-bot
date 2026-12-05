#!/bin/sh
set -eu

# dpkg passes "remove" and rpm 0 on a removal; an upgrade leaves the service running.
case "${1:-}" in
remove | 0)
	if [ -d /run/systemd/system ]; then
		systemctl disable --now garam-bot-daemon.service
	fi
	;;
esac
