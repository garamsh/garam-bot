#!/bin/sh
set -eu

# The account and its groups are systemd-sysusers', the directories under /etc
# are systemd-tmpfiles'; both files serve every package format. Only the engine's
# group membership is left to a command.
systemd-sysusers /usr/lib/sysusers.d/garam-bot.conf
systemd-tmpfiles --create /usr/lib/tmpfiles.d/garam-bot.conf
usermod --append --groups docker garam-bot
# garam's host connector, where it is installed already, reaches the socket as a person does. On a
# first install alone, so that an upgrade does not undo a revocation: Debian passes "configure" with
# no earlier version, rpm passes 1.
first=
case "${1:-}" in
configure) [ -n "${2:-}" ] || first=yes ;;
1) first=yes ;;
esac
if [ -n "$first" ] && getent passwd garam-connector >/dev/null; then
	/usr/bin/garam-bot admit garam-connector
fi

if [ -d /run/systemd/system ]; then
	systemctl daemon-reload
	# An upgrade: a running service takes the new binary.
	systemctl try-restart garam-bot-daemon.service
fi

cat <<'MESSAGE'
garam-bot-daemon is installed and not started.
  Start it:      sudo systemctl enable --now garam-bot-daemon
  Add a person:  sudo garam-bot admit <name>
MESSAGE
