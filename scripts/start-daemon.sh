#!/system/bin/sh
# Autostart helper for rooted Rockchip RK3588 Android displays (e.g. Magisk service.d or init.d).
# Place binary and config.json in /data/local/ski-timing-daemon/

BASE_DIR="/data/local/ski-timing-daemon"
BIN="${BASE_DIR}/ski-timing-daemon-linux-arm64"
CFG="${BASE_DIR}/config.json"
LOG="${BASE_DIR}/logs/boot.log"

mkdir -p "${BASE_DIR}/data" "${BASE_DIR}/logs"

# Wait for Android boot and USB serial enumeration
sleep 10

# Ensure ttyACM0 is readable if present
if [ -e /dev/ttyACM0 ]; then
  chmod 666 /dev/ttyACM0
fi

cd "${BASE_DIR}" || exit 1

# Supervisor loop so the daemon automatically restarts if ever killed by Android LMK
while true; do
  echo "$(date '+%Y-%m-%d %H:%M:%S') starting ski-timing-daemon" >> "${LOG}"
  "${BIN}" -config "${CFG}" >> "${LOG}" 2>&1
  EXIT_CODE=$?
  echo "$(date '+%Y-%m-%d %H:%M:%S') daemon exited with code ${EXIT_CODE}, restarting in 3s" >> "${LOG}"
  sleep 3
done

