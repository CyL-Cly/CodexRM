#!/bin/sh
set -eu
if [ "$(id -u)" -ne 0 ] || [ "$#" -ne 2 ] || [ ! -f "$1" ] || [ ! -f "$2" ]; then
  echo "Usage (as root): $0 /path/to/codexrm-agy-agent /path/to/official/agy" >&2
  exit 2
fi
base=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd)
units='codexrm-agy-agent.service codexrm-agy-acp.socket codexrm-agy-acp@.service codexrm-agy-history.socket codexrm-agy-history@.service codexrm-agy-delete.socket codexrm-agy-delete@.service codexrm-agy-quota.socket codexrm-agy-quota@.service codexrm-agy-models.socket codexrm-agy-models@.service'
opt=/opt/codexrm-agy-agent
etc=/etc/codexrm-agy-agent
state=/var/lib/codexrm-agy-agent
agy=/var/lib/codexrm-agy
for f in "$opt" "$etc" "$state" "$agy"; do
  if [ -e "$f" ] || [ -L "$f" ]; then echo "Refusing to overwrite $f" >&2; exit 2; fi
done
for unit in $units; do
  f=/etc/systemd/system/$unit
  if [ -e "$f" ] || [ -L "$f" ]; then echo "Refusing to overwrite $f" >&2; exit 2; fi
done
for name in rmagent agyworker; do
  if getent passwd "$name" >/dev/null || getent group "$name" >/dev/null; then echo "Account/group already exists: $name" >&2; exit 2; fi
done
/usr/sbin/useradd --system --user-group --home-dir "$state" --shell /usr/sbin/nologin rmagent
/usr/sbin/useradd --system --user-group --home-dir "$agy" --shell /usr/sbin/nologin agyworker
install -d -m 0755 "$opt"
install -d -m 0700 "$etc"
install -d -o rmagent -g rmagent -m 0700 "$state"
install -d -o agyworker -g agyworker -m 0700 "$agy" "$agy/workspace"
install -m 0755 "$1" "$opt/codexrm-agy-agent"
install -m 0755 "$2" "$opt/agy"
install -m 0600 "$base/agent.env.example" "$etc/agent.env"
for unit in $units; do install -m 0644 "$base/$unit" "/etc/systemd/system/$unit"; done
systemctl daemon-reload
printf '%s\n' 'Installed; nothing has been started. Sign in as agyworker, then start codexrm-agy-agent.service.'
