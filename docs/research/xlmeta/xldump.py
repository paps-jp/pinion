# SPDX-License-Identifier: MIT OR Apache-2.0
# Black-box dumper for MinIO xl.meta files, written from the public msgpack
# specification and observation of files only.
import json
import struct
import sys


class R:
    def __init__(self, b, pos=0):
        self.b, self.p = b, pos

    def take(self, n):
        if self.p + n > len(self.b):
            raise ValueError("eof")
        v = self.b[self.p:self.p + n]
        self.p += n
        return v

    def u(self, fmt):
        return struct.unpack(">" + fmt, self.take(struct.calcsize(">" + fmt)))[0]


def dec(r):
    t = r.u("B")
    if t <= 0x7f:
        return t
    if 0x80 <= t <= 0x8f:
        return dmap(r, t & 0x0f)
    if 0x90 <= t <= 0x9f:
        return [dec(r) for _ in range(t & 0x0f)]
    if 0xa0 <= t <= 0xbf:
        return r.take(t & 0x1f).decode("utf-8", "replace")
    if t >= 0xe0:
        return t - 0x100
    if t == 0xc0: return None
    if t == 0xc2: return False
    if t == 0xc3: return True
    if t in (0xc4, 0xc5, 0xc6):
        n = r.u({0xc4: "B", 0xc5: "H", 0xc6: "I"}[t])
        return Bin(r.take(n))
    if t in (0xc7, 0xc8, 0xc9):
        n = r.u({0xc7: "B", 0xc8: "H", 0xc9: "I"}[t])
        typ = r.u("b")
        return {"$ext": typ, "data": r.take(n).hex()}
    if t == 0xca: return r.u("f")
    if t == 0xcb: return r.u("d")
    if 0xcc <= t <= 0xcf: return r.u("BHIQ"[t - 0xcc])
    if 0xd0 <= t <= 0xd3: return r.u("bhiq"[t - 0xd0])
    if 0xd4 <= t <= 0xd8:
        typ = r.u("b")
        return {"$ext": typ, "data": r.take(1 << (t - 0xd4)).hex()}
    if t in (0xd9, 0xda, 0xdb):
        n = r.u({0xd9: "B", 0xda: "H", 0xdb: "I"}[t])
        return r.take(n).decode("utf-8", "replace")
    if t in (0xdc, 0xdd):
        n = r.u("H" if t == 0xdc else "I")
        return [dec(r) for _ in range(n)]
    if t in (0xde, 0xdf):
        return dmap(r, r.u("H" if t == 0xde else "I"))
    raise ValueError("bad type 0x%02x at %d" % (t, r.p - 1))


def dmap(r, n):
    out = {}
    for _ in range(n):
        k = dec(r)
        out[str(k) if not isinstance(k, Bin) else "bin:" + k.b.hex()] = dec(r)
    return out


class Bin:
    def __init__(self, b):
        self.b = b


def try_msgpack_seq(b):
    """Decode b as a sequence of msgpack values if it parses completely."""
    r, vals = R(b), []
    try:
        while r.p < len(b):
            vals.append(dec(r))
    except Exception:
        return None
    return vals


def show(v, depth=0):
    if isinstance(v, Bin):
        inner = try_msgpack_seq(v.b) if len(v.b) < 4096 and depth < 4 else None
        if inner is not None and len(v.b) > 4:
            return {"$bin->msgpack": [show(x, depth + 1) for x in inner]}
        if len(v.b) <= 32:
            return "bin(%d):%s" % (len(v.b), v.b.hex())
        return "bin(%d):%s..." % (len(v.b), v.b[:16].hex())
    if isinstance(v, dict):
        return {k: show(x, depth) for k, x in v.items()}
    if isinstance(v, list):
        return [show(x, depth) for x in v]
    return v


def main():
    b = open(sys.argv[1], "rb").read()
    print("magic=%r version=%d.%d size=%d" % (b[:4], struct.unpack("<H", b[4:6])[0], struct.unpack("<H", b[6:8])[0], len(b)))
    r = R(b, 8)
    vals = []
    while r.p < len(b):
        start = r.p
        try:
            vals.append(dec(r))
        except Exception as e:
            print("stop at", start, e, "remaining", len(b) - start)
            break
    print(json.dumps([show(v) for v in vals], indent=1, ensure_ascii=True, default=str))


if __name__ == "__main__":
    main()
