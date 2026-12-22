import json
import os
import re
import subprocess
import sys

SITE = os.path.abspath(sys.argv[1])
DST = os.path.abspath(sys.argv[2])
sys.argv = [sys.argv[0], os.path.join(SITE, "docs"), DST, "--map-only"]
src = open(os.path.join(os.path.dirname(__file__), "import_docusaurus.py")).read()
ns = {"__name__": "lib"}
exec(src.split("files = {}")[0], ns)
DOCS = os.path.join(SITE, "docs")

ids = {}
for root, _, names in os.walk(DOCS):
    for n in names:
        if n.endswith((".md", ".mdx")):
            rel = os.path.relpath(os.path.join(root, n), DOCS)
            meta, _ = ns["front"](open(os.path.join(root, n)).read())
            d = os.path.dirname(rel)
            stem = re.sub(r"^\d+[-_.]", "", os.path.splitext(n)[0])
            doc_id = os.path.join(d, meta.get("id", stem).strip("\"'")) if d else meta.get("id", stem).strip("\"'")
            ids[doc_id] = os.path.splitext(ns["target"](rel, meta))[0]

bars = json.loads(subprocess.check_output(["node", "-e", "console.log(JSON.stringify(require(process.argv[1])))", os.path.join(SITE, "sidebars.js")]))


def doc(item):
    return item if isinstance(item, str) else item["id"]


def rel(path, folder):
    return os.path.relpath(path, folder)


def write(folder, data):
    os.makedirs(os.path.join(DST, folder), exist_ok=True)
    json.dump(data, open(os.path.join(DST, folder, "meta.json"), "w"), indent=2)
    open(os.path.join(DST, folder, "meta.json"), "a").write("\n")


def category(items):
    return [ids[doc(i)] for i in items if isinstance(i, str) or i.get("type") == "doc"]


guide = {i["label"]: category(i["items"]) for i in bars["guideSidebar"] if isinstance(i, dict) and i.get("type") == "category"}

tutorial = ["index"]
for label in ("Tutorial", "Advanced tutorials", "Security tutorials"):
    pages = [rel(p, "(runtime)/tutorial") for p in guide[label] if p.startswith("(runtime)/tutorial/")]
    pages = [p for p in pages if p != "index"]
    if label != "Tutorial":
        tutorial.append(f"---{label.split()[0]}---")
    tutorial += pages
write("(runtime)/tutorial", {"title": "Tutorial", "pages": tutorial})

for folder, label, title in (("language", "Language", "Language"), ("concepts", "Concepts", "Concepts"), ("howtos", "How-tos", "How-tos")):
    pages = [rel(p, f"(runtime)/{folder}") for p in guide[label]]
    pages = [p for p in pages if p != "index" and p != "getting-started"]
    write(f"(runtime)/{folder}", {"title": title, "pages": ["index", *pages, "..."]})

write("(runtime)", {
    "title": "Runtime",
    "description": "Agents, manifest and tools",
    "icon": "Boxes",
    "root": True,
    "pages": ["index", "install", "language/getting-started", "---Learn---", "tutorial", "concepts", "howtos", "---Build---", "language", "---Ship---", "deployment", "examples", "versioning"],
})
write("(runtime)/deployment", {"title": "Deployment", "pages": ["index", "..."]})
write("(runtime)/examples", {"title": "Examples", "pages": ["index", "..."]})

write("api", {"title": "API", "description": "Connect your product", "icon": "Plug", "root": True, "pages": [rel(p, "api") for p in guide["Developer API"]]})

ref = {i["label"]: category(i["items"]) for i in bars["modulesSidebar"] if isinstance(i, dict) and i.get("type") == "category"}
write("reference", {"title": "Reference", "description": "Modules and runtime features", "icon": "BookOpen", "root": True, "pages": ["index", "modules", "runtime"]})
write("reference/modules", {"title": "Modules", "defaultOpen": True, "pages": [rel(p, "reference/modules") for p in ref["Modules"]]})
write("reference/runtime", {"title": "Runtime in YAML", "defaultOpen": True, "pages": [rel(p, "reference/runtime") for p in ref["Runtime (in YAML)"]]})
print("ok")
