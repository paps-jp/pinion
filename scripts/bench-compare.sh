#!/bin/sh
# SPDX-License-Identifier: MIT OR Apache-2.0
#
# Runs the same warp load test (scripts/bench.sh) against Pinion and other
# S3-compatible servers, one at a time on the same machine, each in Docker
# with a fresh volume, and writes a comparison table (report.md). Only the
# released images of the other servers are run; their source is not used.
# See docs/performance.md.
#
#   scripts/bench-compare.sh                      # every target, 1 drive
#   DRIVES=4 scripts/bench-compare.sh             # 4 drives in one container (erasure coding)
#   TARGETS="pinion rustfs" ROUNDS=3 scripts/bench-compare.sh
#   CPUS=2 MEMORY=4g scripts/bench-compare.sh     # limits for every server
#   DURATION=20s WORKLOADS="put:4KiB get:1MiB" scripts/bench-compare.sh
#
# Targets: pinion (built from this checkout, or PINION_IMAGE), pinion-base
# (another build of Pinion to compare with, PINION_BASE_IMAGE), silo (the
# community fork of MinIO), rustfs, garage, seaweedfs. With DRIVES>1 the
# servers without erasure coding over drives (garage, seaweedfs) are skipped.
# Rounds run the targets in a rotated order so that a slow period of the
# machine does not fall on one target only; the report shows the median.
set -eu
here=$(cd "$(dirname "$0")" && pwd)
targets=${TARGETS:-pinion silo rustfs garage seaweedfs}
rounds=${ROUNDS:-1}
drives=${DRIVES:-1}
stamp=$(date +%Y%m%d-%H%M%S)
out=${OUT:-$PWD/bench-results/compare-$stamp}
net=pinion-bench
port=${HOST_PORT:-19000}
ak=benchaccesskey
sk=benchsecretkey0123456789
bucket=warp-benchmark-bucket
# Garage keys are GK followed by hex.
gak=GK0123456789abcdef01234567
gsk=0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef

silo_image=${SILO_IMAGE:-pgsty/minio:RELEASE.2026-08-04T00-00-00Z}
rustfs_image=${RUSTFS_IMAGE:-rustfs/rustfs:1.0.7}
garage_image=${GARAGE_IMAGE:-dxflrs/garage:v2.6.0}
seaweedfs_image=${SEAWEEDFS_IMAGE:-chrislusf/seaweedfs:4.56}
pinion_image=${PINION_IMAGE:-pinion:bench}
pinion_base_image=${PINION_BASE_IMAGE:-pinion:base}

export MSYS_NO_PATHCONV=1 # Git Bash on Windows: keep /paths in docker arguments
mkdir -p "$out"
docker network create "$net" >/dev/null 2>&1 || true
if [ -z "${PINION_IMAGE:-}" ] && echo " $targets " | grep -q ' pinion '; then
  docker build -q -t "$pinion_image" "$(dirname "$0")/.." >/dev/null
fi

limits=
[ -n "${CPUS:-}" ] && limits="$limits --cpus $CPUS"
[ -n "${MEMORY:-}" ] && limits="$limits --memory $MEMORY"

# data PREFIX: the server's data directories, PREFIX/d{1...N} for N drives.
data() {
  if [ "$drives" -gt 1 ]; then echo "$1/d{1...$drives}"; else echo "$1"; fi
}

# run NAME IMAGE ARGS...: starts the server container NAME.
run() {
  name=$1
  shift
  # shellcheck disable=SC2086 # limits is a list of options
  docker run -d --name "bench-$name" --network "$net" --network-alias "$name" \
    -p "127.0.0.1:$port:$sport" -v "bench-$name:/data" $limits "$@" >/dev/null
}

# start TARGET: starts it and sets sport (its S3 port) and version.
start() {
  case $1 in
  pinion)
    sport=9000
    run pinion -e PINION_ROOT_USER=$ak -e PINION_ROOT_PASSWORD=$sk "$pinion_image" server "$(data /data)"
    version=$(docker run --rm "$pinion_image" version | head -1) ;;
  pinion-base)
    sport=9000
    run pinion-base -e PINION_ROOT_USER=$ak -e PINION_ROOT_PASSWORD=$sk "$pinion_base_image" server "$(data /data)"
    version=$(docker run --rm "$pinion_base_image" version | head -1) ;;
  silo)
    sport=9000
    run silo -e MINIO_ROOT_USER=$ak -e MINIO_ROOT_PASSWORD=$sk "$silo_image" server "$(data /data)"
    version=$silo_image ;;
  rustfs)
    sport=9000
    # RustFS refuses drives that are directories on one disk unless told
    # that this is a test, which is what every target gets here.
    run rustfs -e RUSTFS_ACCESS_KEY=$ak -e RUSTFS_SECRET_KEY=$sk -e "RUSTFS_VOLUMES=$(data /data)" \
      -e RUSTFS_UNSAFE_BYPASS_DISK_CHECK=true "$rustfs_image"
    version=$rustfs_image ;;
  garage)
    sport=3900
    # Garage creates the bucket warp uses and allows the key on it.
    cfg=$out/garage.toml
    cat >"$cfg" <<EOF
metadata_dir = "/data/meta"
data_dir = "/data/data"
replication_factor = 1
rpc_bind_addr = "[::]:3901"
rpc_secret = "$(printf '%064d' 0)"
[s3_api]
s3_region = "us-east-1"
api_bind_addr = "[::]:3900"
EOF
    run garage -v "$cfg:/etc/garage.toml:ro" -e GARAGE_DEFAULT_ACCESS_KEY=$gak \
      -e GARAGE_DEFAULT_SECRET_KEY=$gsk -e GARAGE_DEFAULT_BUCKET=$bucket \
      "$garage_image" /garage server --single-node --default-bucket
    version=$garage_image ;;
  seaweedfs)
    sport=8333
    cfg=$out/seaweedfs-s3.json
    cat >"$cfg" <<EOF
{"identities": [{"name": "bench", "credentials": [{"accessKey": "$ak", "secretKey": "$sk"}],
  "actions": ["Admin", "Read", "List", "Tagging", "Write"]}]}
EOF
    run seaweedfs -v "$cfg:/etc/s3.json:ro" "$seaweedfs_image" server -dir=/data -s3 \
      -s3.config=/etc/s3.json -master.volumeSizeLimitMB=1024
    version=$seaweedfs_image ;;
  *)
    echo "bench-compare: unknown target $1" >&2
    exit 2 ;;
  esac
}

# keys TARGET: the access and secret key warp uses for it.
keys() {
  if [ "$1" = garage ]; then echo "$gak $gsk"; else echo "$ak $sk"; fi
}

# ready TARGET: waits until the server stores an object (up to 2 minutes).
ready() {
  set -- $(keys "$1")
  url=http://127.0.0.1:$port/$bucket
  i=0
  code=none
  while [ $i -lt 120 ]; do
    if [ "$(docker inspect -f '{{.State.Running}}' "bench-$target" 2>/dev/null)" != true ]; then
      echo "bench-compare: $target stopped" >&2
      break
    fi
    curl -s -m 5 -o /dev/null --aws-sigv4 aws:amz:us-east-1:s3 -u "$1:$2" -X PUT "$url" || true
    code=$(curl -s -m 5 -o /dev/null -w '%{http_code}' --aws-sigv4 aws:amz:us-east-1:s3 -u "$1:$2" \
      -H 'x-amz-content-sha256: UNSIGNED-PAYLOAD' -X PUT --data-binary ready "$url/ready" || true)
    if [ "$code" = 200 ]; then
      curl -s -m 5 -o /dev/null --aws-sigv4 aws:amz:us-east-1:s3 -u "$1:$2" \
        -H 'x-amz-content-sha256: UNSIGNED-PAYLOAD' -X DELETE "$url/ready" || true
      return 0
    fi
    sleep 1
    i=$((i + 1))
  done
  echo "bench-compare: $target did not become ready (last HTTP status $code)" >&2
  docker logs --tail 50 "bench-$target" >&2 || true
  return 1
}

stop() {
  docker rm -f "bench-$1" >/dev/null 2>&1 || true
  docker volume rm "bench-$1" >/dev/null 2>&1 || true
}
trap 'for t in $targets; do stop "$t"; done' EXIT

{
  echo "date: $(date -u +%Y-%m-%dT%H:%M:%SZ)"
  echo "drives: $drives  rounds: $rounds  cpus: ${CPUS:-unlimited}  memory: ${MEMORY:-unlimited}"
  echo "docker host: $(docker info --format '{{.OperatingSystem}} / {{.NCPU}} CPUs / {{.MemTotal}} bytes' 2>/dev/null)"
} >"$out/env.txt"

r=1
order=$targets
while [ $r -le "$rounds" ]; do
  for target in $order; do
    if [ "$drives" -gt 1 ] && { [ "$target" = garage ] || [ "$target" = seaweedfs ]; }; then
      continue
    fi
    echo "=== round $r: $target"
    stop "$target"
    start "$target"
    if ! ready "$target"; then
      stop "$target"
      exit 1
    fi
    echo "$target: $version" >>"$out/versions.txt"
    set -- $(keys "$target")
    TARGET=$target:$sport TARGET_NETWORK=$net ACCESS_KEY=$1 SECRET_KEY=$2 \
      OUT=$out/$target/r$r sh "$here/bench.sh"
    stop "$target"
  done
  # Rotate: the first target of this round runs last in the next one.
  case $order in
  *" "*) order="${order#* } ${order%% *}" ;;
  esac
  r=$((r + 1))
done
sort -u -o "$out/versions.txt" "$out/versions.txt"
(cd "$here/.." && go run ./scripts/benchreport "$out") >"$out/report.md"
cat "$out/report.md"
echo "results: $out"
