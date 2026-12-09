#!/usr/bin/env bash
# Sets the clock from the Date header of an HTTPS server when NTP cannot
# sync (some networks block NTP, UDP port 123) and the Pi has no battery
# clock. The hub logs every door event with its time, so it must be right.
# Run as root (smarthome-time.service does it at boot).
set -euo pipefail
if [ "$(timedatectl show -p NTPSynchronized --value)" = yes ]; then
  echo "clock already synchronized by NTP"
  exit 0
fi
for url in https://www.google.com https://www.cloudflare.com; do
  d=$(curl -sfI --max-time 5 "$url" | tr -d '\r' | sed -n 's/^[Dd]ate: //p') || continue
  if [ -n "$d" ] && date -s "$d" >/dev/null; then
    echo "clock set from $url: $(date)"
    exit 0
  fi
done
echo "could not set the clock (no network?)" >&2
exit 1
