#!/usr/bin/env bash
# SPDX-FileCopyrightText: (C) 2026 Intel Corporation
# SPDX-License-Identifier: Apache-2.0

set -Eeuo pipefail

cd -- "$(dirname -- "${BASH_SOURCE[0]}")"
app=(docker compose -f compose.yaml)
monitoring=(docker compose -f compose.dashboards.yaml)

fail() {
    printf '[ERROR] %s\n' "$*" >&2
    exit 1
}

on_error() {
    local status=$?
    trap - ERR
    printf '\n[ERROR] Deployment failed (exit %s). Existing volumes were retained.\n' "$status" >&2
    "${app[@]}" ps -a >&2 || true
    "${monitoring[@]}" ps -a >&2 || true
    printf 'Inspect logs with: docker compose -f <compose-file> logs --tail=100\n' >&2
    exit "$status"
}
trap on_error ERR

if [[ $# -gt 1 || ( $# -eq 1 && $1 != --check && $1 != --help ) ]]; then
    fail 'Usage: bash redeploy.sh [--check | --help]'
fi
if [[ ${1:-} == --help ]]; then
    printf 'Usage: bash redeploy.sh [--check | --help]\n'
    printf 'Recreate Metrics Manager, then Prometheus/Grafana. Named volumes are retained.\n'
    printf 'Set GF_SECURITY_ADMIN_PASSWORD before running. --check only validates prerequisites.\n'
    exit 0
fi

for executable in docker python3 hostname; do
    command -v "$executable" >/dev/null || fail "Required command not found: $executable"
done
docker info >/dev/null
docker compose version
docker compose up --help | python3 -c '
import sys
text = sys.stdin.read()
sys.exit(0 if "--wait-timeout" in text else "Docker Compose with --wait-timeout is required")
'

export HARDWARE_TELEMETRY_ENABLED="${HARDWARE_TELEMETRY_ENABLED:-true}"
export ENABLE_TEMPERATURE="${ENABLE_TEMPERATURE:-true}"
export ENABLE_NETWORK="${ENABLE_NETWORK:-true}"
export ENABLE_STORAGE="${ENABLE_STORAGE:-true}"
export ENABLE_RAPL="${ENABLE_RAPL:-true}"
export ENABLE_INTERRUPTS="${ENABLE_INTERRUPTS:-true}"
export ENABLE_POWERSTAT_EXTRA="${ENABLE_POWERSTAT_EXTRA:-false}"
export ENABLE_TURBOSTAT="${ENABLE_TURBOSTAT:-false}"
export ENABLE_NETWORK_VIRTUAL="${ENABLE_NETWORK_VIRTUAL:-false}"
export METRICS_MANAGER_HOSTNAME="${METRICS_MANAGER_HOSTNAME:-$(hostname)}"

for option in HARDWARE_TELEMETRY_ENABLED ENABLE_TEMPERATURE ENABLE_NETWORK ENABLE_STORAGE \
    ENABLE_RAPL ENABLE_INTERRUPTS ENABLE_POWERSTAT_EXTRA ENABLE_TURBOSTAT ENABLE_NETWORK_VIRTUAL; do
    [[ ${!option} == true || ${!option} == false ]] || fail "$option must be true or false"
done

if [[ -z ${GF_SECURITY_ADMIN_PASSWORD:-} ]]; then
    [[ -t 0 ]] || fail 'Set GF_SECURITY_ADMIN_PASSWORD in the environment before running.'
    read -r -s -p 'Grafana administrator password: ' GF_SECURITY_ADMIN_PASSWORD
    printf '\n'
fi
[[ -n ${GF_SECURITY_ADMIN_PASSWORD:-} ]] || fail 'Grafana administrator password cannot be empty.'
export GF_SECURITY_ADMIN_PASSWORD

"${app[@]}" config --quiet
app_network=$("${app[@]}" config --format json | python3 -c '
import json, sys
print(json.load(sys.stdin)["networks"]["metric-network"]["name"])
')
export METRICS_MANAGER_NETWORK="$app_network"
"${monitoring[@]}" config --quiet
printf '[INFO] Host: %s; shared network: %s\n' "$METRICS_MANAGER_HOSTNAME" "$app_network"
printf '[INFO] Metrics: hardware=%s temperature=%s network=%s storage=%s RAPL=%s interrupts=%s\n' \
    "$HARDWARE_TELEMETRY_ENABLED" "$ENABLE_TEMPERATURE" "$ENABLE_NETWORK" \
    "$ENABLE_STORAGE" "$ENABLE_RAPL" "$ENABLE_INTERRUPTS"

if [[ ${1:-} == --check ]]; then
    printf '[OK] Prerequisites and both Compose configurations validated. No containers changed.\n'
    exit 0
fi

remove_deployment() {
    local file=$1
    local containers
    containers=$(docker compose -f "$file" ps -a -q)
    if [[ -n $containers ]]; then
        printf '[INFO] Removing existing deployment: %s (volumes retained)\n' "$file"
    else
        printf '[INFO] No containers for %s; cleaning up any remaining project network.\n' "$file"
    fi
    docker compose -f "$file" down
}

remove_deployment compose.dashboards.yaml
remove_deployment compose.yaml

printf '[INFO] Deploying Metrics Manager...\n'
"${app[@]}" up -d --wait --wait-timeout 180 metrics-manager
printf '[INFO] Deploying Prometheus and Grafana...\n'
"${monitoring[@]}" up -d --wait --wait-timeout 180

printf '[INFO] Checking live CPU telemetry through Grafana-to-Prometheus networking...\n'
telemetry_ready=false
for attempt in {1..15}; do
    if "${monitoring[@]}" exec -T grafana wget -q -O - \
        'http://prometheus:9090/api/v1/query?query=clamp%28100-last_over_time%28cpu_usage_idle%7Bjob%3D%22metrics-manager%22%2Ccpu%3D%22cpu-total%22%7D%5B10s%5D%29%2C0%2C100%29' \
        | python3 -c '
import json, math, os, sys
payload = json.load(sys.stdin)
results = payload.get("data", {}).get("result", [])
valid = payload.get("status") == "success" and any(
    item["metric"].get("host") == os.environ["METRICS_MANAGER_HOSTNAME"]
    and math.isfinite(float(item["value"][1])) for item in results
)
sys.exit(0 if valid else 1)
'; then
        telemetry_ready=true
        break
    fi
    printf '[INFO] Waiting for a fresh CPU sample (%s/15)...\n' "$attempt"
    sleep 2
done
[[ $telemetry_ready == true ]] || fail 'Containers are healthy, but fresh CPU telemetry is missing.'

"${app[@]}" ps
"${monitoring[@]}" ps
printf '\n[OK] Metrics Manager, Prometheus and Grafana are healthy; live CPU telemetry verified.\n'
printf 'Grafana: http://%s (user: admin)\n' "$("${monitoring[@]}" port grafana 3000)"
printf 'Prometheus: http://%s\n' "$("${monitoring[@]}" port prometheus 9090)"
printf 'Remote browser access requires port forwarding. Optional GPU/NPU sensors depend on hardware.\n'