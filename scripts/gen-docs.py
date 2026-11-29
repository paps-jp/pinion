# SPDX-License-Identifier: MIT OR Apache-2.0
# Regenerates docs/reference/cli.md and docs/reference/errors.md: python scripts/gen-docs.py .
import glob
import re
import sys
import os

root = sys.argv[1]


def read(p):
    return open(os.path.join(root, p), encoding='utf-8').read()


consts = {}
for f in sorted(glob.glob(os.path.join(root, 'internal/cli/*.go'))):
    f = os.path.relpath(f, root)
    for m in re.finditer(r'const (\w+) = `([^`]*)`', read(f), re.S):
        consts[m.group(1)] = m.group(2)
    for m in re.finditer(r'const (\w+) = "((?:[^"\\]|\\.)*)"', read(f)):
        consts.setdefault(m.group(1), m.group(2).replace('\\"', '"'))

rows = []
for m in re.finditer(r'\{"([a-z]+)", ("[^"]*"|\w+), "([^"]*)", \w+\}', read('internal/cli/cli.go')):
    name, usage, summary = m.group(1), m.group(2), m.group(3)
    usage = usage.strip('"') if usage.startswith('"') else consts.get(usage, usage)
    rows.append((name, usage, summary))
out = ["# CLI reference", "",
       "Generated from `internal/cli/cli.go`. Every command accepts `--output json` (one JSON document per line) and `--insecure`. "
       "Exit codes: 0 success, 1 error, 2 usage error. Unknown commands run `pinion-<name>` from PATH (CLI plugins).", ""]
for name, usage, summary in rows:
    out.append("## pinion %s\n\n%s.\n\n```\npinion %s\n```\n" % (name, summary, usage))
open(os.path.join(root, 'docs/reference/cli.md'), 'w', encoding='utf-8', newline='\n').write("\n".join(out))

Q = r'"((?:[^"\\]|\\.)*)"'
pat = re.compile(r'(\w+)\s*=\s*def\("(\w+)", http\.Status(\w+),\s*' + Q + r',\s*' + Q + r'\)', re.S)
items = []
for m in pat.finditer(read('internal/s3err/errors.go')):
    items.append((m.group(2), m.group(3), m.group(4), m.group(5)))
pat2 = re.compile(r'&s3err\.Error\{Code: "(\w+)", StatusCode: http\.Status(\w+),\s*Message:\s*' + Q + r',?\s*(?:Hint:\s*' + Q + r')?', re.S)
for f in ['internal/s3/policy.go', 'internal/s3/cors.go']:
    for m in pat2.finditer(read(f)):
        items.append((m.group(1), m.group(2), m.group(3), m.group(4) or ''))


def cell(s):
    return s.replace('\\"', '"').replace('|', '\\|')


lines = ["# Error codes", "",
         "S3 errors returned by Pinion. Codes are a stable contract. Each error carries an actionable `<Hint>` in the XML body "
         "and the `X-Pinion-Hint` header (handlers add request-specific hints where useful).", "",
         "| Code | HTTP | Message | Hint |", "|---|---|---|---|"]
seen = set()
for code, st, msg, hint in items:
    if (code, msg) in seen:
        continue
    seen.add((code, msg))
    lines.append("| `%s` | %s | %s | %s |" % (code, st, cell(msg), cell(hint)))
lines += ["", "Admin API errors are JSON: `{\"error\":{\"code\",\"message\",\"hint\"}}` (codes: AccessDenied, NotFound, AlreadyExists, "
          "PolicyInUse, BuiltinPolicy, InvalidRequest, InvalidBackup, InvalidPassphrase, NoSuchBucket, MethodNotAllowed, NotImplemented, InternalError)."]
open(os.path.join(root, 'docs/reference/errors.md'), 'w', encoding='utf-8', newline='\n').write("\n".join(lines) + "\n")
print(len(rows), "commands,", len(seen), "errors")
