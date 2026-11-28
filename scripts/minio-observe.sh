#!/bin/sh
# SPDX-License-Identifier: MIT OR Apache-2.0
#
# Black-box observation of MinIO's on-disk format (AGENTS.md rule 1): runs a
# released MinIO image with 1, 4 and 8 drives, writes the corpus from
# internal/minioformat/corpus_test.go through S3, and copies the drives out.
# The result is internal/minioformat/testdata/corpus.tar.gz, which the
# reader tests decode; docs/minio-format.md describes what was found.
#
#   scripts/minio-observe.sh                  # pgsty/minio:latest
#   MINIO_IMAGE=minio/minio:RELEASE... scripts/minio-observe.sh
#   KEEP=1 scripts/minio-observe.sh           # keep ./minio-observe for inspection
set -eu
image=${MINIO_IMAGE:-pgsty/minio:latest}
work=$PWD/minio-observe
user=obsroot
pass=obsroot-secret-key
port=19100
rm -rf "$work"
mkdir -p "$work"
winpath() { if command -v cygpath >/dev/null 2>&1; then cygpath -m "$1"; else echo "$1"; fi; }

for n in 1 4 8; do
  name=pinion-observe-$n
  docker rm -f "$name" >/dev/null 2>&1 || true
  if [ "$n" = 1 ]; then drives=/data; else drives="/data/d{1...$n}"; fi
  MSYS_NO_PATHCONV=1 docker run -d --name "$name" -p 127.0.0.1:$port:9000 \
    -e MINIO_ROOT_USER=$user -e MINIO_ROOT_PASSWORD=$pass "$image" server "$drives" >/dev/null
  for i in $(seq 1 30); do
    curl -fs http://127.0.0.1:$port/minio/health/ready >/dev/null 2>&1 && break
    sleep 1
  done
  out=$work/obs$n
  mkdir -p "$out"
  PINION_OBSERVE_ENDPOINT=http://127.0.0.1:$port PINION_OBSERVE_OUT=$(winpath "$out") \
    PINION_OBSERVE_USER=$user PINION_OBSERVE_PASSWORD=$pass \
    go test ./internal/minioformat -run TestWriteCorpus -count=1 >/dev/null
  sleep 2
  MSYS_NO_PATHCONV=1 docker cp "$name:/data" "$(winpath "$out/data")"
  docker exec "$name" minio --version | head -1 > "$out/minio-version.txt"
  docker rm -f "$name" >/dev/null
done

tar -czf internal/minioformat/testdata/corpus.tar.gz -C "$work" obs1 obs4 obs8
ls -l internal/minioformat/testdata/corpus.tar.gz
[ -n "${KEEP:-}" ] || rm -rf "$work"
