import os
import re
import sys

SRC = os.path.abspath(sys.argv[1])
DST = os.path.abspath(sys.argv[2])
ONLY = set(sys.argv[3:])
HANDWRITTEN = {os.path.join("(runtime)", "index.mdx")}
unresolved = 0
TABS = {"gateway", "api", "reference"}
CALLOUT = {"note": "info", "info": "info", "tip": "idea", "warning": "warn", "caution": "warn", "danger": "error"}
KEEP = ("title", "description", "sidebar_label")


def front(text):
    if not text.startswith("---\n"):
        return {}, text
    end = text.index("\n---\n", 4)
    meta = {}
    for line in text[4:end].splitlines():
        m = re.match(r"^([A-Za-z_]+):\s*(.*)$", line)
        if m:
            meta[m.group(1)] = m.group(2).strip()
    return meta, text[end + 5:]


def target(rel, meta):
    d, name = os.path.split(rel)
    stem = re.sub(r"^\d+[-_.]", "", os.path.splitext(name)[0])
    slug = meta.get("slug", "").strip("\"'")
    if slug == "/" or (slug.endswith("/") and slug.strip("/") == d) or stem in ("index", "README"):
        stem = "index"
    else:
        stem = meta.get("id", stem).strip("\"'")
    top = d.split("/")[0] if d else ""
    base = d if top in TABS else os.path.join("(runtime)", d)
    return os.path.normpath(os.path.join(base, stem + ".mdx"))


def url(out):
    u = re.sub(r"\(runtime\)/?", "", out)
    u = re.sub(r"\.mdx$", "", u)
    u = re.sub(r"(^|/)index$", "", u)
    return "/docs/" + u if u else "/docs"


def table_pipes(line):
    if not line.lstrip().startswith("|"):
        return line
    return re.sub(r"`[^`]*`", lambda m: re.sub(r"(?<!\\)\|", r"\\|", m.group(0)), line)


def admonitions(body):
    out, stack, fence = [], [], False
    for line in body.split("\n"):
        if re.match(r"^\s*```", line):
            fence = not fence
        if fence or re.match(r"^\s*```", line):
            out.append(line)
            continue
        line = table_pipes(line)
        m = re.match(r"^:::([a-z]+)\s*(.*)$", line)
        if m and m.group(1) in CALLOUT:
            title = m.group(2).strip()
            attr = f' title="{title}"' if title else ""
            out.append(f'<Callout type="{CALLOUT[m.group(1)]}"{attr}>')
            out.append("")
            stack.append(1)
        elif line.strip() == ":::" and stack:
            stack.pop()
            out.append("")
            out.append("</Callout>")
        else:
            out.append(line)
    return "\n".join(out)


def lead(body, meta):
    body = body.lstrip("\n")
    h1 = re.match(r"^# ([^\n]*)\n+", body)
    if h1:
        if "title" not in meta:
            meta["title"] = h1.group(1).strip().replace("`", "")
        body = body[h1.end():]
    if "description" in meta:
        return body, meta
    para, _, rest = body.partition("\n\n")
    flat = " ".join(para.split())
    if flat and len(flat) <= 300 and not re.match(r"^[`|!<>#\-*\d\[]", flat) and "](" not in flat and not flat.endswith(":") and not re.search(r"[`*_<{]", flat):
        meta["description"] = flat
        return rest.lstrip("\n"), meta
    return body, meta


def yaml(v):
    v = v.strip()
    if v[:1] in "\"'":
        return v
    return '"' + v.replace("\\", "\\\\").replace('"', '\\"') + '"'


files = {}
NOT_PAGES = {"assets", "design"}
for root, dirs, names in os.walk(SRC):
    if root == SRC:
        dirs[:] = [d for d in dirs if d not in NOT_PAGES]
        names = [n for n in names if n != "README.md"]
    for n in names:
        if n.endswith((".md", ".mdx")):
            rel = os.path.relpath(os.path.join(root, n), SRC)
            meta, _ = front(open(os.path.join(root, n)).read())
            files[rel] = target(rel, meta)

if not ONLY:
    for root, _, names in os.walk(DST):
        for n in names:
            p = os.path.join(root, n)
            if n.endswith(".mdx") and os.path.relpath(p, DST) not in HANDWRITTEN:
                os.remove(p)

for rel, out in files.items():
    if (ONLY and rel not in ONLY) or out in HANDWRITTEN:
        continue
    meta, body = front(open(os.path.join(SRC, rel)).read())
    body, meta = lead(body, meta)
    body = admonitions(body)

    def link(m):
        href = m.group(2)
        path, _, anchor = href.partition("#")
        if not path or re.match(r"^[a-z]+:|^/", path):
            return m.group(0)
        src = os.path.normpath(os.path.join(os.path.dirname(rel), path))
        cands = [src, src + ".md", src + ".mdx", os.path.join(src, "index.md"), os.path.join(src, "index.mdx")]
        hit = next((c for c in cands if c in files), None)
        if hit is None and not os.path.splitext(src)[1]:
            hit = next((k for k in files if os.path.dirname(k) == src and files[k].endswith("index.mdx")), None)
        if hit is None:
            global unresolved
            unresolved += 1
            print("unresolved", rel, href, file=sys.stderr)
            return m.group(0)
        return f"{m.group(1)}({url(files[hit])}{'#' + anchor if anchor else ''})"

    parts = re.split(r"(^\s*```[\s\S]*?^\s*```[ \t]*$)", body, flags=re.M)
    body = "".join(x if i % 2 else re.sub(r"(\[(?:`[^`]*`|[^\]`])*\])\(([^)\s]+)\)", link, x) for i, x in enumerate(parts))
    for k in ("title", "sidebar_label"):
        if k in meta:
            meta[k] = meta[k].replace("`", "")
    head = "\n".join(f"{k}: {yaml(meta[k])}" for k in KEEP if k in meta)
    dest = os.path.join(DST, out)
    os.makedirs(os.path.dirname(dest), exist_ok=True)
    open(dest, "w").write(f"---\n{head}\n---\n\n{body.rstrip()}\n")

print(f"{len(files)} pages converted, {unresolved} unresolved links")
sys.exit(1 if unresolved else 0)
