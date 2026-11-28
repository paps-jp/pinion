# SPDX-License-Identifier: MIT OR Apache-2.0
# Prototype: reconstruct objects from MinIO drive directories using only
# observed file structure (black-box research; no MinIO source used).
#   python recover.py truth.json DRIVE_DIR [DRIVE_DIR...]
import datetime
import hashlib
import json
import os
import sys
import uuid

sys.path.insert(0, os.path.dirname(__file__))
from xldump import R, Bin, dec  # noqa: E402

HASH = 32  # observed per-block checksum size


def parse_xlmeta(b):
    assert b[:4] == b"XL2 ", "not an xl.meta file"
    r = R(b, 8)
    meta = dec(r)
    crc = dec(r)
    inline = {}
    if r.p < len(b):
        dec(r)  # inline-data format version (observed: 1)
        m = dec(r)
        inline = {k: v.b for k, v in m.items()}
    mr = R(meta.b)
    _hv, _mv, count = dec(mr), dec(mr), dec(mr)
    versions = []
    for _ in range(count):
        hdr = dec(R(dec(mr).b))
        body = dec(R(dec(mr).b))
        versions.append((hdr, body))
    return versions, inline, crc


def vid_of(idbin):
    raw = idbin.b if isinstance(idbin, Bin) else bytes(idbin)
    return "null" if raw == b"\0" * 16 else str(uuid.UUID(bytes=raw))


def strip_blocks(data, size, block, hash_first=True):
    """Remove the per-block checksum from one shard stream."""
    out, p, left = bytearray(), 0, size
    while left > 0:
        n = min(block, left)
        if hash_first:
            out += data[p + HASH:p + HASH + n]
        else:
            out += data[p:p + n]
        p += HASH + n
        left -= n
    return bytes(out)


def shard_size(block, m):
    return (block + m - 1) // m


def read_version(drives, bucket, key, obj, inline_by_drive):
    """Reassemble one object version from the data shards of all drives."""
    m, block, dist = obj["EcM"], obj["EcBSize"], obj["EcDist"]
    vid = vid_of(obj["ID"])
    inline = "x-minio-internal-inline-data" in (obj.get("MetaSys") or {})
    ddir = str(uuid.UUID(bytes=obj["DDir"].b)) if isinstance(obj.get("DDir"), Bin) else None
    # shard index (1-based) held by each drive: dist[drive_position] per observation
    out = bytearray()
    for pi, pnum in enumerate(obj["PartNums"] or [1]):
        psize = obj["PartSizes"][pi]
        nblocks = (psize + block - 1) // block if psize else 0
        shards = {}
        for di, d in enumerate(drives):
            if inline:
                raw = inline_by_drive[di].get(vid)
            else:
                path = os.path.join(d, bucket, *key.split("/"), ddir, "part.%d" % pnum)
                raw = open(path, "rb").read() if os.path.exists(path) else None
            if raw is None:
                continue
            shards[dist[di]] = raw
        for bi in range(nblocks):
            bsize = min(block, psize - bi * block)
            ss = shard_size(bsize, m)
            full_ss = shard_size(block, m)
            piece = bytearray()
            for s in range(1, m + 1):
                raw = shards.get(s)
                if raw is None:
                    raise RuntimeError("data shard %d missing (needs Reed-Solomon decode)" % s)
                off = bi * (HASH + full_ss)
                piece += raw[off + HASH:off + HASH + ss]
            out += piece[:bsize]
    return bytes(out)


def scan(drives):
    first = drives[0]
    for bucket in sorted(os.listdir(first)):
        if bucket.startswith("."):
            continue
        broot = os.path.join(first, bucket)
        for dirpath, dirnames, filenames in os.walk(broot):
            if "xl.meta" not in filenames:
                continue
            key = os.path.relpath(dirpath, broot).replace(os.sep, "/")
            dirnames[:] = [d for d in dirnames if not os.path.exists(os.path.join(dirpath, d, "part.1"))]
            metas = []
            for d in drives:
                p = os.path.join(d, bucket, *key.split("/"), "xl.meta")
                metas.append(parse_xlmeta(open(p, "rb").read()) if os.path.exists(p) else (None, {}, None))
            versions = metas[0][0]
            for hdr, body in versions:
                yield bucket, key, hdr, body, metas


def main():
    truth = {(t["Bucket"], t["Key"], t["VersionID"] or "null"): t for t in json.load(open(sys.argv[1], encoding="utf-8"))}
    drives = sys.argv[2:]
    ok = bad = 0
    seen = set()
    for bucket, key, hdr, body, metas in scan(drives):
        if body["Type"] == 2:
            vid = vid_of(body["DelObj"]["ID"])
            t = truth.get((bucket, key, vid))
            seen.add((bucket, key, vid))
            good = t is not None and t["DeleteMarker"]
            ok += good
            bad += not good
            print("%-4s %-9s %-22s %-36s delete-marker" % ("OK" if good else "BAD", bucket, key, vid))
            continue
        obj = body["V2Obj"]
        vid = vid_of(obj["ID"])
        seen.add((bucket, key, vid))
        # each drive's own xl.meta carries its own inline shard and EcIndex
        per_drive_inline = [m[1] for m in metas]
        try:
            data = read_version(drives, bucket, key, obj, per_drive_inline)
        except Exception as e:
            print("ERR  %s/%s %s: %s" % (bucket, key, vid, e))
            bad += 1
            continue
        md5 = hashlib.md5(data).hexdigest()
        usr = obj.get("MetaUsr") or {}
        mtime = datetime.datetime.fromtimestamp(obj["MTime"] / 1e9, datetime.timezone.utc)
        t = truth.get((bucket, key, vid))
        problems = []
        if t is None:
            problems.append("not in truth")
        else:
            if md5 != t["MD5"]:
                problems.append("md5 %s != %s" % (md5, t["MD5"]))
            if len(data) != t["Size"]:
                problems.append("size")
            if usr.get("etag") != t["ETag"]:
                problems.append("etag %s != %s" % (usr.get("etag"), t["ETag"]))
            if usr.get("content-type") != t["ContentType"]:
                problems.append("content-type")
            tl = t["LastModified"][:23]
            if mtime.strftime("%Y-%m-%dT%H:%M:%S.%f")[:23] != tl:
                problems.append("mtime %s != %s" % (mtime.isoformat(), tl))
            want_tags = "&".join("%s=%s" % kv for kv in sorted((t.get("Tags") or {}).items()))
            if want_tags and usr.get("X-Amz-Tagging") != want_tags:
                problems.append("tags %r" % usr.get("X-Amz-Tagging"))
        status = "OK" if not problems else "BAD"
        ok += not problems
        bad += bool(problems)
        print("%-4s %-9s %-22s %-36s %9d bytes  mtime=%s  %s" % (status, bucket, key[:22], vid, len(data),
              mtime.strftime("%Y-%m-%dT%H:%M:%S.%fZ"), "; ".join(problems)))
    missing = set(truth) - seen
    for m in sorted(missing):
        print("MISS", m)
    print("\nrecovered OK: %d, problems: %d, missing: %d (of %d in ground truth)" % (ok, bad, len(missing), len(truth)))
    sys.exit(0 if bad == 0 and not missing else 1)


if __name__ == "__main__":
    main()
