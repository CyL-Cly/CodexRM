#!/usr/bin/env bash
# Run only in a disposable GitHub-hosted Linux VM: the installer creates real systemd users and units.
set -euo pipefail
if [[ ${GITHUB_ACTIONS:-} != true || ${RUNNER_ENVIRONMENT:-} != github-hosted || $# != 1 ]]; then
    echo 'Run this test on a disposable GitHub-hosted systemd runner.' >&2
    exit 2
fi
work=$(mktemp -d "$RUNNER_TEMP/codexrm-agy-install.XXXXXXXX")
unzip -q "$1" -d "$work"
chmod +x "$work/codexrm-agy-agent"
"$work/codexrm-agy-agent" -help >"$work/help" 2>&1
grep -q -- '-check-quota' "$work/help"
printf '#!/bin/sh\nexit 99\n' > "$work/agy-fixture"
chmod +x "$work/agy-fixture"
sudo sh "$work/deploy/antigravity/install-debian.sh" "$work/codexrm-agy-agent" "$work/agy-fixture"
units=()
for kind in acp history delete models quota; do
    units+=("codexrm-agy-$kind.socket")
    [[ $(systemctl show -p User --value "codexrm-agy-$kind@test.service") == agyworker ]]
done
[[ $(systemctl show -p User --value codexrm-agy-agent.service) == rmagent ]]
if systemctl is-active --quiet codexrm-agy-agent.service; then exit 1; fi
sudo systemctl start "${units[@]}"
for kind in acp history delete models quota; do
    [[ $(stat -c '%U:%G:%a' "/run/codexrm-agy-agent/$kind.sock") == root:rmagent:660 ]]
done
sudo -u rmagent test -w /run/codexrm-agy-agent/acp.sock
if sudo -u agyworker test -w /run/codexrm-agy-agent/acp.sock; then exit 1; fi
if sudo -u rmagent test -x /var/lib/codexrm-agy; then exit 1; fi
if sudo -u agyworker test -x /var/lib/codexrm-agy-agent; then exit 1; fi
before=$(sudo sha256sum /opt/codexrm-agy-agent/codexrm-agy-agent)
set +e
sudo sh "$work/deploy/antigravity/install-debian.sh" "$work/codexrm-agy-agent" "$work/agy-fixture"
status=$?
set -e
[[ $status == 2 && $(sudo sha256sum /opt/codexrm-agy-agent/codexrm-agy-agent) == "$before" ]]
sudo systemctl stop "${units[@]}"
echo 'Antigravity installer and user/socket isolation passed.'
