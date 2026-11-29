"""Print a summary of captured fixtures: per scenario, each request's encoding and envelope item types.

Usage: python3 summarize.py <fixtures-dir> [--full] [--check-scrub <needle> ...]

--check-scrub decodes every body and fails (exit 1) if any needle (e.g. a username or
hostname) appears in a request.json or a decoded body.
"""
import glob, gzip, json, os, sys, zlib

root = sys.argv[1]
full = "--full" in sys.argv
needles = []
if "--check-scrub" in sys.argv:
    needles = [n.encode() for n in sys.argv[sys.argv.index("--check-scrub") + 1:] if n]
hits = 0


def decode(body, enc):
    if enc == "gzip":
        return gzip.decompress(body)
    if enc == "deflate":
        return zlib.decompress(body)
    if enc == "br":
        import brotli
        return brotli.decompress(body)
    return body


def items(raw):
    out, pos = [], 0
    nl = raw.find(b"\n")
    hdr = json.loads(raw[:nl]) if nl >= 0 else {}
    pos = nl + 1
    while pos < len(raw):
        nl = raw.find(b"\n", pos)
        if nl < 0:
            break
        ih = json.loads(raw[pos:nl])
        pos = nl + 1
        if "length" in ih:
            payload = raw[pos:pos + ih["length"]]
            pos += ih["length"] + 1
        else:
            nl = raw.find(b"\n", pos)
            nl = len(raw) if nl < 0 else nl
            payload = raw[pos:nl]
            pos = nl + 1
        out.append((ih, payload))
    return hdr, out


for req in sorted(glob.glob(os.path.join(root, "*", "*", "request*.json"))):
    d = os.path.dirname(req)
    suffix = os.path.basename(req)[len("request"):-len(".json")]
    meta = json.load(open(req))
    body = open(os.path.join(d, "body" + suffix + ".bin"), "rb").read()
    h = {k.lower(): v for k, v in meta["headers"].items()}
    enc = (h.get("content-encoding") or [""])[0]
    label = os.path.relpath(d, root) + (suffix or "")
    if needles:
        blob = open(req, "rb").read()
        try:
            blob += decode(body, enc)
        except Exception:
            blob += body
        for n in needles:
            if n in blob:
                print(f"SCRUB HIT {n!r} in {label}")
                hits += 1
        continue
    if meta["method"] != "POST":
        print(f"{label}: {meta['method']} {meta['path']} (no body)")
        continue
    try:
        raw = decode(body, enc)
        hdr, its = items(raw)
        types = [i[0].get("type") for i in its]
        print(f"{label}: {meta['method']} {meta['path']} enc={enc or 'none'} items={types}")
        if full:
            print("   envelope header:", hdr)
            for ih, p in its:
                print("   item", ih, p[:600])
    except Exception as e:
        print(f"{label}: {meta['method']} {meta['path']} enc={enc or 'none'} DECODE ERROR {e}")

if needles:
    print("scrub check:", "FAILED" if hits else "clean")
    sys.exit(1 if hits else 0)
