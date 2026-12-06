#!/bin/sh
set -eu

# The docker group is made where no engine is installed yet; an engine's package keeps it.
for group in garam-bot garam-bot-users docker; do
	getent group "$group" >/dev/null || groupadd --system "$group"
done
getent passwd garam-bot >/dev/null ||
	useradd --system --gid garam-bot --home-dir /var/lib/garam-bot-daemon --no-create-home \
		--shell /usr/sbin/nologin garam-bot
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
