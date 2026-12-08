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

# The connector's account, there before the package, is admitted by the first install alone.
useradd --system garam-connector
connector=/etc/garam-bot/admit.d/$(id -u garam-connector)
case $package in
*.deb) apt-get install -y -q --no-install-recommends "$package" ;;
*.rpm) dnf install -y -q --setopt=install_weak_deps=False "$package" ;;
*.pkg.tar.zst) pacman -U --noconfirm "$package" ;;
*) fail "$package is neither a .deb, an .rpm, nor an Arch package" ;;
esac
[ -f "$connector" ] || fail "the first install did not admit garam-connector"
garam-bot admit --revoke garam-connector
case $package in
*.deb) apt-get install -y -q --no-install-recommends --reinstall "$package" ;;
*.rpm) dnf reinstall -y -q "$package" ;;
*.pkg.tar.zst) pacman -U --noconfirm "$package" ;;
esac
[ ! -e "$connector" ] || fail "installing again undid the revocation of garam-connector"

systemd-analyze verify "/usr/lib/systemd/system/$unit"
getent passwd garam-bot >/dev/null || fail "no account garam-bot"
for group in garam-bot garam-bot-users docker; do
	getent group "$group" >/dev/null || fail "no group $group"
done
id -nG garam-bot | grep -qw docker || fail "garam-bot is not in docker"
[ -z "$(getent group garam-bot-users | cut -d: -f4)" ] || fail "the package added a member to garam-bot-users"

useradd --create-home member
useradd --create-home outsider
useradd --create-home person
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

# The polkit action is one polkitd reads, bound to "garam-bot admit" alone.
action=sh.garam.bot.admit
pkaction --action-id "$action" --verbose >/tmp/action || fail "polkit does not list $action"
grep -q "exec.path -> /usr/bin/garam-bot$" /tmp/action || fail "$action names another program"
grep -q "exec.argv1 -> admit$" /tmp/action || fail "$action is not bound to the admit subcommand"
grep -q "implicit active: *auth_admin$" /tmp/action || fail "$action does not ask for an administrator"

# A process of person's, running before the admission, reaches the socket once admitted, with no
# restart of it or of the daemon.
pid=$(systemctl show -p MainPID --value "$unit")
uid=$(id -u person)
answers=/tmp/answers
: >"$answers"
chmod 666 "$answers"
runuser -u person -- sh -c "while sleep 0.5; do
	curl -s --max-time 5 -o /dev/null -w '%{http_code}\n' --unix-socket $socket http://localhost/daemon/versions >>$answers
done" &
waiting=$!
answered() {
	for _ in $(seq 20); do
		[ "$(tail -n 1 "$answers")" = "$1" ] && return
		sleep 0.5
	done
	fail "person's running process is answered [$(tail -n 1 "$answers")], want $1"
}
answered 000
# pkexec runs the command without a password only where the rule below matches the package's
# action, so its success shows that pkexec picks that action for "garam-bot admit".
cat >/etc/polkit-1/rules.d/10-install-test.rules <<RULES
polkit.addRule(function(action, subject) {
	if (action.id == "$action" && subject.user == "outsider") return polkit.Result.YES;
});
RULES
sleep 2
runuser -u outsider -- pkexec garam-bot admit "$uid" || fail "pkexec garam-bot admit failed"
[ -f "/etc/garam-bot/admit.d/$uid" ] || fail "no admission file for $uid"
answered 200
! versions outsider >/dev/null 2>&1 || fail "admitting person let outsider reach the socket"
! runuser -u outsider -- pkexec garam-bot daemon --help >/dev/null 2>&1 ||
	fail "the action lets pkexec run another subcommand"
runuser -u outsider -- pkexec garam-bot admit --revoke "$uid" || fail "pkexec garam-bot admit --revoke failed"
answered 000
[ ! -e "/etc/garam-bot/admit.d/$uid" ] || fail "the admission file for $uid is left"
garam-bot admit person
answered 200
[ "$(systemctl show -p MainPID --value "$unit")" = "$pid" ] || fail "the daemon was restarted"
mode "$socket" "660 garam-bot:garam-bot-users"
systemctl restart "$unit"
answered 200
garam-bot admit --revoke person
answered 000
kill "$waiting"

# Revoking also ends the daemon's own admission, not only the ACL: "late" joins the group after the
# daemon read its members, so the socket lets it in by the group and the daemon alone decides.
useradd --create-home late
usermod -aG garam-bot-users late
answers_late() {
	for _ in $(seq 20); do
		code=$(versions late) || fail "late cannot reach the socket by the group"
		[ "$code" = "$1" ] && return
		sleep 0.5
	done
	fail "late is answered $code, want $1"
}
answers_late 403
garam-bot admit late
answers_late 200
garam-bot admit --revoke late
answers_late 403

garam-bot admit person
case $package in
*.deb) apt-get remove -y -q garam-bot-daemon ;;
*.rpm) dnf remove -y -q garam-bot-daemon ;;
*.pkg.tar.zst) pacman -R --noconfirm garam-bot-daemon ;;
esac
! systemctl is-active --quiet "$unit" || fail "$unit still runs after the removal"
[ ! -e /usr/bin/garam-bot ] || fail "/usr/bin/garam-bot is left after the removal"
case $package in
*.deb)
	[ -f "/etc/garam-bot/admit.d/$uid" ] || fail "a removal without purge forgot who was admitted"
	apt-get purge -y -q garam-bot-daemon
	;;
esac
[ ! -e /etc/garam-bot/admit.d ] || fail "who was admitted is left after the purge or removal"

echo "install test: $package passed"
