#!/bin/sh
# pacman's pre_remove, called on a removal alone; an upgrade runs pre_upgrade.
set -eu

if [ -d /run/systemd/system ]; then
	systemctl disable --now garam-bot-daemon.service
fi
