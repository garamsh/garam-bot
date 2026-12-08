#!/bin/sh
# pacman calls post_install on a first install alone; an upgrade calls post_upgrade
# instead, so the connector is admitted here without a version test.
set -eu

# The account and its groups are systemd-sysusers', the directories under /etc
# are systemd-tmpfiles'; both files serve every package format.
systemd-sysusers /usr/lib/sysusers.d/garam-bot.conf
systemd-tmpfiles --create /usr/lib/tmpfiles.d/garam-bot.conf
usermod --append --groups docker garam-bot

# garam's host connector, where it is installed already, reaches the socket as a person does.
if getent passwd garam-connector >/dev/null; then
	/usr/bin/garam-bot admit garam-connector
fi

if [ -d /run/systemd/system ]; then
	systemctl daemon-reload
	systemctl try-restart garam-bot-daemon.service
fi

cat <<'MESSAGE'
garam-bot-daemon is installed and not started.
  Start it:      sudo systemctl enable --now garam-bot-daemon
  Add a person:  sudo garam-bot admit <name>
MESSAGE
