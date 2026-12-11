#!/usr/bin/env bash
# Start, inspect and stop the API for end-to-end checks in CI (used by claude-fix.yml).
#   verify-app.sh start | stop | logs
#   verify-app.sh get '/api/v1/weather?lat=40.7&lon=-74.0'
#   verify-app.sh post '/api/v1/sensor/readings' '{"latitude":40.7,"longitude":-74.0,"temperature":70,"humidity":40}'
# get/post add the throwaway API key.
set -euo pipefail
cd "$(dirname "$0")/../.."

DIR=.claude-tmp/app
PORT=6769
BASE="http://127.0.0.1:$PORT"
KEY=ci-verify-key  # throwaway; only valid for this local run
mkdir -p "$DIR"

request() {  # METHOD PATH [JSON]
  local args=(-sS -X "$1" -H "X-API-Key: $KEY" -w '\nHTTP %{http_code}\n' "$BASE$2")
  [ -n "${3:-}" ] && args+=(-H 'Content-Type: application/json' --data "$3")
  curl "${args[@]}"
}

case "${1:-}" in
  start)
    go build -o "$DIR/server" ./cmd/server
    API_KEY="$KEY" SENSOR_DATA_FILE="$DIR/sensor_readings.jsonl" PORT="$PORT" GIN_MODE=release \
      nohup "$DIR/server" >"$DIR/app.log" 2>&1 &
    echo $! >"$DIR/pid"
    # There is no health route: any HTTP answer (401 without a key) means it is listening.
    for _ in $(seq 1 30); do
      if curl -sS -o /dev/null "$BASE/api/v1/sensor/readings" 2>/dev/null; then echo "API is up on $BASE"; exit 0; fi
      if ! kill -0 "$(cat "$DIR/pid")" 2>/dev/null; then echo "API exited during startup:"; tail -50 "$DIR/app.log"; exit 1; fi
      sleep 1
    done
    echo "API did not answer in 30s:"; tail -50 "$DIR/app.log"; exit 1
    ;;
  stop)
    if [ -f "$DIR/pid" ]; then kill "$(cat "$DIR/pid")" 2>/dev/null || true; rm -f "$DIR/pid"; fi
    ;;
  logs) tail -200 "$DIR/app.log" ;;
  get) request GET "${2:?path}" ;;
  post) request POST "${2:?path}" "${3:-}" ;;
  *) echo "usage: $0 start|stop|logs|get PATH|post PATH [JSON]" >&2; exit 2 ;;
esac
