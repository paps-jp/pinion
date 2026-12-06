#!/bin/sh
# SPDX-License-Identifier: MIT OR Apache-2.0
#
# Load test with warp (the released minio/warp image; only the tool is run,
# its source is not used) against Pinion in Docker, or against any S3 server.
# Writes one text summary and one warp data file per workload to
# ./bench-results/<timestamp>/. See docs/performance.md.
#
#   scripts/bench.sh                        # build this checkout, 1 drive
#   DRIVES=4 scripts/bench.sh               # erasure set of 4 drives (EC:2)
#   PINION_IMAGE=pinion:dev scripts/bench.sh
#   DURATION=1m CONCURRENT=64 scripts/bench.sh
#   WORKLOADS="put:4KiB get:1MiB" scripts/bench.sh
#   SERVER_ENV="PINION_INLINE_MAX=0" scripts/bench.sh
#                                           # extra variables for the server (space separated)
#   TARGET=host:9000 ACCESS_KEY=... SECRET_KEY=... scripts/bench.sh
#                                           # an existing server (e.g. for comparison)
#   TARGET_NETWORK=NET                      # reach TARGET on this Docker network (default: host)
#
# scripts/bench-compare.sh runs this against Pinion and other S3 servers.
#
# Compare two runs: docker run --rm -v "$PWD/bench-results:/r" minio/warp:v1.3.1 \
#   cmp /r/<before>/put-4KiB.json.zst /r/<after>/put-4KiB.json.zst
set -eu
warp=${WARP_IMAGE:-minio/warp:v1.3.1}
image=${PINION_IMAGE:-pinion:bench}
duration=${DURATION:-30s}
concurrent=${CONCURRENT:-20}
drives=${DRIVES:-1}
workloads=${WORKLOADS:-put:4KiB put:1MiB put:16MiB get:4KiB get:1MiB get:16MiB stat:4KiB list:1KiB mixed:64KiB}
prep_gib=${PREP_GIB:-2}
min_free_gib=${MIN_FREE_GIB:-30}
stamp=$(date +%Y%m%d-%H%M%S)
out=${OUT:-$PWD/bench-results/$stamp}
net=pinion-bench
mkdir -p "$out"

# bytes SIZE: 4KiB, 16MiB, 1GiB or a plain number of bytes.
bytes() {
  case $1 in
    *KiB) echo $(( ${1%KiB} * 1024 )) ;;
    *MiB) echo $(( ${1%MiB} * 1024 * 1024 )) ;;
    *GiB) echo $(( ${1%GiB} * 1024 * 1024 * 1024 )) ;;
    *) echo "$1" ;;
  esac
}

# check_space stops the run when the disk holding the results is nearly full
# (on Docker Desktop for Windows and macOS that is usually also the disk of
# Docker's virtual disk file).
check_space() {
  free_kib=$(df -Pk "$out" | awk 'NR==2 {print $4}')
  if [ "$free_kib" -lt $(( min_free_gib * 1024 * 1024 )) ]; then
    echo "bench: only $(( free_kib / 1024 / 1024 )) GiB free on the disk of $out (MIN_FREE_GIB=$min_free_gib); stopping" >&2
    exit 1
  fi
}
check_space
# Git Bash on Windows rewrites /paths in arguments; docker needs them as is.
export MSYS_NO_PATHCONV=1

docker network create "$net" >/dev/null 2>&1 || true
if [ -n "${TARGET:-}" ]; then
  host=$TARGET
  ak=${ACCESS_KEY:?set ACCESS_KEY for TARGET}
  sk=${SECRET_KEY:?set SECRET_KEY for TARGET}
  netarg=--network=${TARGET_NETWORK:-host}
else
  if [ -z "${PINION_IMAGE:-}" ]; then
    docker build -q -t "$image" .
  fi
  ak=benchaccess
  sk=benchsecretkey123
  data=/data
  if [ "$drives" -gt 1 ]; then
    data="/data/d{1...$drives}"
  fi
  envargs=
  for kv in ${SERVER_ENV:-}; do
    envargs="$envargs -e $kv"
  done
  docker rm -f pinion-bench >/dev/null 2>&1 || true
  # shellcheck disable=SC2086 # envargs is a list of -e options
  docker run -d --name pinion-bench --network "$net" --network-alias pinion \
    -e PINION_ROOT_USER=$ak -e PINION_ROOT_PASSWORD=$sk $envargs \
    "$image" server "$data" >/dev/null
  trap 'docker rm -f pinion-bench >/dev/null 2>&1 || true' EXIT
  host=pinion:9000
  netarg=--network=$net
  docker exec pinion-bench pinion wait --timeout 60s http://127.0.0.1:9000 >/dev/null
fi

{
  echo "date: $(date -u +%Y-%m-%dT%H:%M:%SZ)"
  echo "target: ${TARGET:-pinion ($image, $drives drive(s))}"
  [ -z "${TARGET:-}" ] && echo "version: $(docker exec pinion-bench pinion version 2>/dev/null | head -1)"
  echo "warp: $warp  duration: $duration  concurrent: $concurrent"
  echo "docker host: $(docker info --format '{{.OperatingSystem}} / {{.NCPU}} CPUs / {{.MemTotal}} bytes' 2>/dev/null)"
} >"$out/env.txt"
cat "$out/env.txt"

for w in $workloads; do
  op=${w%%:*}
  size=${w#*:}
  name=$op-$size
  echo "== $name"
  # shellcheck disable=SC2086
  docker run --rm $netarg -v "$out:/out" "$warp" "$op" --no-color \
    --host "$host" --access-key "$ak" --secret-key "$sk" \
    --obj.size "$size" --duration "$duration" --concurrent "$concurrent" \
    --benchdata "/out/$name" 2>&1 | tee "$out/$name.txt" | tail -n 12
done
echo "results: $out"
