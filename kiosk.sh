#!/usr/bin/env bash
# Opens the dashboard full screen on the official 7" touchscreen.
# One-time setup:   sudo apt install -y chromium
# Autostart at login: mkdir -p ~/.config/autostart && cp smarthome-kiosk.desktop ~/.config/autostart/
# (not ~/.config/labwc/autostart: that file replaces the system one and the
# desktop panel would disappear). Close the kiosk with the power button in the
# dashboard's top bar (admin PIN) or Alt+F4.
set -euo pipefail
URL="${1:-http://127.0.0.1:8080}"

# Wait for the hub to answer before opening the browser.
for _ in $(seq 1 60); do
  curl -fs "$URL/api/state" >/dev/null && break
  sleep 1
done

exec chromium --kiosk --incognito --noerrdialogs --disable-infobars \
  --disable-translate --disable-features=TranslateUI --overscroll-history-navigation=0 \
  --disable-pinch --check-for-update-interval=31536000 --ozone-platform=wayland \
  "$URL"
