#!/bin/sh
# Starts "garam-bot daemon" with its socket shared with garam-bot-users and each member of that group
# admitted by uid, since the daemon checks a peer's uid and not its groups (interface 12 T-4). The
# group is for scripts: its members are read once, so a change takes effect at the service's next
# start. A person is admitted live by "garam-bot admit" instead (ADR 0057).
set -eu

entry=$(getent group garam-bot-users)
gid=$(printf '%s' "$entry" | cut -d: -f3)
admit=
for member in $(printf '%s' "$entry" | cut -d: -f4 | tr ',' ' '); do
	# A name the group still lists after its account is gone admits nobody.
	if uid=$(id -u "$member" 2>/dev/null); then
		admit="$admit --admit-uid=$uid"
	fi
done

# shellcheck disable=SC2086 # each admitted uid is a word of its own
exec /usr/bin/garam-bot daemon --socket-group="$gid" $admit "$@"
