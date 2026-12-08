#!/bin/sh
# Installs the Arch package given as $1 in a container that runs no systemd and
# checks what it installs, without starting the service. `make test-package-arch`
# runs it; it changes the machine it runs on.
set -eu

package=$1
unit=/usr/lib/systemd/system/garam-bot-daemon.service

fail() {
	echo "install test: $*" >&2
	exit 1
}

pacman -U --noconfirm "$package"

for file in \
	/usr/bin/garam-bot \
	/usr/lib/garam-bot/daemon-start \
	"$unit" \
	/etc/garam-bot/daemon.env \
	/etc/garam-bot/declarations/workspaceclass-standard.yaml \
	/etc/garam-bot/bindings \
	/etc/garam-bot/admit.d \
	/usr/lib/sysusers.d/garam-bot.conf \
	/usr/lib/tmpfiles.d/garam-bot.conf \
	/usr/share/polkit-1/actions/sh.garam.bot.admit.policy
do
	[ -e "$file" ] || fail "$file is not installed"
done

getent passwd garam-bot >/dev/null || fail "systemd-sysusers made no account garam-bot"
[ "$(id -gn garam-bot)" = garam-bot ] || fail "garam-bot's group is not garam-bot"
for group in garam-bot garam-bot-users docker; do
	getent group "$group" >/dev/null || fail "systemd-sysusers made no group $group"
done
id -nG garam-bot | grep -qw docker || fail "garam-bot is not in docker"
[ -z "$(getent group garam-bot-users | cut -d: -f4)" ] || fail "the package added a member to garam-bot-users"

systemd-analyze verify "$unit" || fail "$unit does not verify"

pacman -R --noconfirm garam-bot-daemon
[ ! -e /usr/bin/garam-bot ] || fail "/usr/bin/garam-bot is left after the removal"
[ ! -e /etc/garam-bot ] || fail "/etc/garam-bot is left after the removal"

echo "install test: $package passed"
