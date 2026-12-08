#!/bin/sh
# pacman's post_upgrade: the files are replaced, so a running service takes the new
# binary. A first install's admission is not repeated.
set -eu

systemd-sysusers /usr/lib/sysusers.d/garam-bot.conf
systemd-tmpfiles --create /usr/lib/tmpfiles.d/garam-bot.conf
usermod --append --groups docker garam-bot

if [ -d /run/systemd/system ]; then
	systemctl daemon-reload
	systemctl try-restart garam-bot-daemon.service
fi
