#!/bin/sh
# SPDX-License-Identifier: MIT OR Apache-2.0
#
# Runs ceph/s3-tests (s3tests/functional/test_s3.py) against Pinion in
# Docker and writes the results to ./s3-tests-results (results.xml and
# pytest.log). See docs/compat.md.
#
#   scripts/s3-tests.sh            # build the image from this checkout
#   PINION_IMAGE=pinion:dev scripts/s3-tests.sh
set -eu
out=${OUT:-$PWD/s3-tests-results}
image=${PINION_IMAGE:-pinion:s3-tests}
net=pinion-s3-tests
mkdir -p "$out"
if [ -z "${PINION_IMAGE:-}" ]; then
  docker build -q -t "$image" .
fi
docker network create "$net" >/dev/null 2>&1 || true
docker rm -f pinion-s3-tests >/dev/null 2>&1 || true
key=$(head -c 32 /dev/urandom | base64)
# SSE-C over plain HTTP and a KMS key, as the suite expects (test only).
docker run -d --name pinion-s3-tests --network "$net" --network-alias pinion \
  -e PINION_ROOT_USER=s3tmain -e PINION_ROOT_PASSWORD=s3tmain-secret-key \
  -e PINION_KMS_SECRET_KEY="s3t-key:$key" -e PINION_SSEC_INSECURE=1 \
  "$image" server /data >/dev/null
sleep 3
docker exec pinion-s3-tests pinion alias set local http://127.0.0.1:9000 s3tmain s3tmain-secret-key >/dev/null
docker exec pinion-s3-tests pinion admin user add local s3talt s3talt-secret-key --policy readwrite >/dev/null
docker exec pinion-s3-tests pinion admin user add local s3ttenant s3ttenant-secret-key --policy readwrite >/dev/null
for k in testkey-1 testkey-2; do
  docker exec pinion-s3-tests pinion admin kms key create local $k >/dev/null
done

cat > "$out/s3tests.conf" <<EOF
[DEFAULT]
host = pinion
port = 9000
is_secure = False
ssl_verify = False

[fixtures]
bucket prefix = s3t-{random}-

[s3 main]
display_name = main
user_id = s3tmain
email = main@example.com
api_name = default
access_key = s3tmain
secret_key = s3tmain-secret-key
kms_keyid = testkey-1
kms_keyid2 = testkey-2

[s3 alt]
display_name = alt
user_id = s3talt
email = alt@example.com
access_key = s3talt
secret_key = s3talt-secret-key

[s3 tenant]
display_name = tenant
user_id = s3ttenant
email = tenant@example.com
access_key = s3ttenant
secret_key = s3ttenant-secret-key
tenant = testx

[iam]
email = s3@example.com
user_id = s3tmain
access_key = s3tmain
secret_key = s3tmain-secret-key
display_name = iam

[iam root]
access_key = s3tmain
secret_key = s3tmain-secret-key
user_id = s3tmain
email = main@example.com

[iam alt root]
access_key = s3talt
secret_key = s3talt-secret-key
user_id = s3talt
email = alt@example.com

[webidentity]
EOF

docker run --rm --network "$net" -v "$out:/work" python:3.12 sh -c '
  set -e
  apt-get update -qq >/dev/null && apt-get install -y -qq git >/dev/null 2>&1
  git clone -q --depth 1 https://github.com/ceph/s3-tests /s3-tests
  cd /s3-tests && pip install -q -r requirements.txt >/dev/null 2>&1
  S3TEST_CONF=/work/s3tests.conf python -m pytest s3tests/functional/test_s3.py -q -p no:cacheprovider \
    --junitxml=/work/results.xml \
    -m "not fails_on_aws and not lifecycle_expiration and not lifecycle_transition and not cloud_transition and not sse_s3_rgw" \
    > /work/pytest.log 2>&1 || true
  tail -1 /work/pytest.log'
docker rm -f pinion-s3-tests >/dev/null
