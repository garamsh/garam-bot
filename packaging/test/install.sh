#!/bin/sh
# Installs the package given as $1 on a booted systemd, checks what it installs and removes it.
# `make test-packages` runs it in a disposable container; it changes the machine it runs on.
set -eu

package=$1
unit=garam-bot-daemon.service
socket=/run/garam-bot-daemon/api.sock

fail() {
	echo "install test: $*" >&2
	exit 1
}

mode() {
	got=$(stat -c '%a %U:%G' "$1")
	[ "$got" = "$2" ] || fail "$1 is [$got], want [$2]"
}

versions() {
	runuser -u "$1" -- curl -sS --max-time 5 -o /dev/null -w '%{http_code}' \
		--unix-socket "$socket" http://localhost/daemon/versions
}

case $package in
*.deb) apt-get install -y -q --no-install-recommends "$package" ;;
*.rpm) dnf install -y -q --setopt=install_weak_deps=False "$package" ;;
*) fail "$package is neither a .deb nor a .rpm" ;;
esac

systemd-analyze verify "/usr/lib/systemd/system/$unit"
getent passwd garam-bot >/dev/null || fail "no account garam-bot"
for group in garam-bot garam-bot-users docker; do
	getent group "$group" >/dev/null || fail "no group $group"
done
id -nG garam-bot | grep -qw docker || fail "garam-bot is not in docker"
[ -z "$(getent group garam-bot-users | cut -d: -f4)" ] || fail "the package added a member to garam-bot-users"

useradd --create-home member
useradd --create-home outsider
usermod -aG garam-bot-users member
systemctl enable --now "$unit"
for _ in $(seq 30); do
	[ -S "$socket" ] && break
	sleep 1
done
systemctl is-active --quiet "$unit" || { journalctl -u "$unit" --no-pager; fail "$unit is not active"; }

mode /run/garam-bot-daemon "710 garam-bot:garam-bot-users"
mode "$socket" "660 garam-bot:garam-bot-users"
mode /var/lib/garam-bot-daemon "700 garam-bot:garam-bot-users"
code=$(versions member) || fail "a member of garam-bot-users cannot reach the socket"
[ "$code" = 200 ] || fail "a member of garam-bot-users is answered $code"
! versions outsider >/dev/null 2>&1 || fail "an account outside garam-bot-users reached the socket"

case $package in
*.deb) apt-get remove -y -q garam-bot-daemon ;;
*.rpm) dnf remove -y -q garam-bot-daemon ;;
esac
! systemctl is-active --quiet "$unit" || fail "$unit still runs after the removal"
[ ! -e /usr/bin/garam-bot ] || fail "/usr/bin/garam-bot is left after the removal"

echo "install test: $package passed"
