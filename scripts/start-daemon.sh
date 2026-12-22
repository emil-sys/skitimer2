#!/system/bin/sh
# Autostart helper for rooted Rockchip RK3588 Android displays (e.g. Magisk service.d or init.d).
# Place binary and config.json in /data/local/ski-timing-daemon/
# Logs are rotated internally by ski-timing-daemon (logging.file_path / max_size_mb / max_backups),
# so stdout/stderr redirection uses /dev/null to prevent unbounded flash growth.

BASE_DIR="/data/local/ski-timing-daemon"
BIN="${BASE_DIR}/ski-timing-daemon-linux-arm64"
CFG="${BASE_DIR}/config.json"

mkdir -p "${BASE_DIR}/data"

# Wait for Android boot and USB serial enumeration
sleep 10

# Ensure ttyACM0 is readable if present
if [ -e /dev/ttyACM0 ]; then
  chmod 666 /dev/ttyACM0
fi

cd "${BASE_DIR}" || exit 1

# Supervisor loop so the daemon automatically restarts if ever killed by Android LMK
while true; do
  nohup "${BIN}" -config "${CFG}" >/dev/null 2>&1
  sleep 3
done
