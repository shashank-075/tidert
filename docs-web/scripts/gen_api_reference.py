import json
import os
import re
import shutil
import sys

import subprocess

SPEC = os.path.abspath(sys.argv[1])
DST = os.path.abspath(sys.argv[2])
BASE = "/docs/api/reference"
GENERATED = "{/* Generated from runtime/internal/transport/server/openapi/v1.yaml by docs-web/scripts/gen_api_reference.py. Edit the spec, not this page. */}"
page_of = {}
HOST = "https://agents.example.com"

def load(path):
    js = "const y=require('yaml');process.stdout.write(JSON.stringify(y.parse(require('fs').readFileSync(process.argv[1],'utf8'),{merge:true,maxAliasCount:-1})))"
    return json.loads(subprocess.check_output(["node", "-e", js, os.path.abspath(path)], cwd=os.path.dirname(os.path.abspath(__file__))))


spec = load(SPEC)
error_resp = spec["components"]["responses"]["Error"]
catalog = error_resp.get("x-error-catalog", {})
common_errors = error_resp.get("x-common-errors", {})
events = spec["components"].get("x-events", {})
schemas = spec["components"]["schemas"]
params_lib = spec["components"].get("parameters", {})
responses_lib = spec["components"].get("responses", {})

PAGES = [
    ("conversations", "Conversations", "Open a conversation, send messages, answer what the agent asks, and follow it.", ["Conversations"]),
    ("conversation-files", "Conversation files", "Read, write and review the files of a conversation's workspace.", ["Conversation files"]),
    ("all-conversations-stream", "Stream of every conversation", "Follow all the conversations of a user, or of the project, on one stream.", ["Events"]),
    ("agents", "Agents", "Find agents, read what their interface needs, and call them in one shot.", ["Agents"]),
    ("skills-and-snippets", "Skills and saved prompts", "What each user teaches an agent, and the prompts they keep.", ["Skills", "Snippets"]),
    ("connectors", "Connectors", "The services each user connects with their own account.", ["Connectors"]),
    ("users-and-plans", "Users and plans", "Your users, their client tokens, their plans and their usage.", ["Users", "Plans", "Account"]),
    ("files", "Files", "Upload a file once and attach it to any message.", ["Files"]),
    ("channels", "Channels", "Link the people who write on a messaging platform to your users, and reach them there.", ["Channels"]),
    ("knowledge", "Knowledge", "Knowledge bases, their documents and search.", ["Knowledge"]),
    ("workspace", "Workspace", "On a self-hosted runtime, the folders users choose.", ["Workspace"]),
    ("audio", "Audio", "Turn speech into text.", ["Audio"]),
    ("replay", "Replay", "Run a recorded conversation again, with its tools answering from the recording.", ["Replay"]),
    ("reference-files", "Machine-readable reference", "This reference as OpenAPI, and short guides for coding assistants.", ["Reference"]),
]


def ref_name(ref):
    return ref.rsplit("/", 1)[-1]


def resolve(node):
    seen = 0
    while isinstance(node, dict) and "$ref" in node and seen < 20:
        ref = node["$ref"]
        parts = ref.lstrip("#/").split("/")
        target = spec
        for p in parts:
            target = target[p]
        node = target
        seen += 1
    return node


def anchor(name):
    return re.sub(r"[^a-z0-9]+", "-", name.lower()).strip("-")


def obj_link(name):
    return BASE + "/objects#" + anchor(name)


def type_of(node):
    if not isinstance(node, dict):
        return "any"
    if "$ref" in node:
        target = resolve(node)
        name = ref_name(node["$ref"])
        if node["$ref"].startswith("#/components/schemas/") and "/properties/" not in node["$ref"]:
            return name
        return type_of(target)
    for key in ("oneOf", "anyOf"):
        if key in node:
            return " | ".join(type_of(n) for n in node[key])
    t = node.get("type")
    if isinstance(t, list):
        return " | ".join(type_of({**node, "type": x}) for x in t)
    if "enum" in node and t in (None, "string", "integer", "boolean", "number"):
        return " | ".join(json.dumps(v) for v in node["enum"])
    if t == "array":
        inner = type_of(node.get("items", {}))
        return ("(" + inner + ")[]") if "|" in inner else inner + "[]"
    if t == "object":
        if "additionalProperties" in node and isinstance(node["additionalProperties"], dict):
            return "map<string, " + type_of(node["additionalProperties"]) + ">"
        return "object"
    if t == "string" and node.get("format") in ("date-time", "binary", "email"):
        return {"date-time": "string (date-time)", "binary": "binary", "email": "string (email)"}[node["format"]]
    return t or "any"


def schema_ref(node):
    if isinstance(node, dict) and "$ref" in node and node["$ref"].startswith("#/components/schemas/") and "/properties/" not in node["$ref"]:
        return ref_name(node["$ref"])
    if isinstance(node, dict) and node.get("type") == "array":
        return schema_ref(node.get("items", {}))
    return None


def limits(node):
    node = resolve(node) if isinstance(node, dict) and "$ref" in node and "/properties/" in node.get("$ref", "") else node
    if not isinstance(node, dict):
        return ""
    out = []
    for k, label in (("minLength", "min length"), ("maxLength", "max length"), ("minimum", "min"), ("maximum", "max"), ("minItems", "min items"), ("maxItems", "max items"), ("maxProperties", "max keys")):
        if k in node:
            out.append(f"{label} {node[k]}")
    return ", ".join(out)


def jsx_text(s):
    s = s or ""
    s = re.sub(r"\s*\n\s*", " ", s.strip())
    pieces = re.split(r"(`[^`]+`|\[[^\]]+\]\([^)]+\))", s)
    out = []
    for p in pieces:
        if not p:
            continue
        if p.startswith("`") and p.endswith("`"):
            out.append("<code>{" + json.dumps(p[1:-1]) + "}</code>")
        elif p.startswith("[") and p.endswith(")"):
            label, href = re.match(r"\[([^\]]+)\]\(([^)]+)\)", p).groups()
            if href.startswith("#"):
                href = BASE + "/objects" + href
            out.append("<a href={" + json.dumps(href) + "}>" + jsx_text(label) + "</a>")
        else:
            out.append("{" + json.dumps(p) + "}")
    return "<>" + "".join(out) + "</>" if out else "''"


def md_text(s):
    s = (s or "").strip()
    s = re.sub(r"\]\((#[^)]+)\)", lambda m: "](" + BASE + "/objects" + m.group(1) + ")", s)
    out = []
    for line in s.split("\n"):
        pieces = re.split(r"(`[^`]+`)", line)
        esc = []
        for p in pieces:
            if p.startswith("`") and p.endswith("`") and len(p) > 1:
                esc.append(p)
            else:
                esc.append(p.replace("{", "\\{").replace("}", "\\}").replace("<", "&lt;").replace(">", "&gt;"))
        out.append("".join(esc))
    return "\n".join(out)


def rows_of(node, prefix="", depth=0, required=()):
    node_r = resolve(node) if isinstance(node, dict) and "$ref" in node else node
    rows = []
    if not isinstance(node_r, dict):
        return rows
    props = node_r.get("properties", {})
    req = set(node_r.get("required", []))
    for name, prop in props.items():
        full = prefix + name
        desc = prop.get("description") if isinstance(prop, dict) else None
        target = resolve(prop) if isinstance(prop, dict) and "$ref" in prop else prop
        if desc is None and isinstance(target, dict):
            desc = target.get("description", "")
        extra = limits(prop if "$ref" not in (prop or {}) else target)
        row = {"name": full, "type": type_of(prop), "required": name in req, "description": desc or "", "default": (target or {}).get("default") if isinstance(target, dict) else None, "limits": extra, "link": schema_ref(prop)}
        rows.append(row)
        inner = target
        if isinstance(inner, dict) and inner.get("type") == "array":
            inner = inner.get("items", {})
            inner = resolve(inner) if isinstance(inner, dict) and "$ref" in inner and "/properties/" in inner["$ref"] else inner
            sub = full + "[]."
        else:
            sub = full + "."
        if depth < 2 and isinstance(inner, dict) and "$ref" not in inner and inner.get("properties"):
            rows.extend(rows_of(inner, sub, depth + 1))
    return rows


def type_table(rows):
    if not rows:
        return ""
    lines = ["<TypeTable", "  type={{"]
    for r in rows:
        desc = r["description"]
        if r["limits"]:
            desc = (desc + " " if desc else "") + "(" + r["limits"] + ")"
        fields = [f"description: {jsx_text(desc)}"]
        fields.append(f"type: {json.dumps(r['type'])}")
        if r["link"]:
            fields.append(f"typeDescriptionLink: {json.dumps(obj_link(r['link']))}")
        if r["required"]:
            fields.append("required: true")
        if r.get("default") is not None:
            fields.append(f"default: {json.dumps(json.dumps(r['default']))}")
        lines.append(f"    {json.dumps(r['name'])}: {{ {', '.join(fields)} }},")
    lines += ["  }}", "/>", ""]
    return "\n".join(lines)


def placeholder(name):
    return "{" + name + "}"


def sample_value(node, depth=0):
    node = resolve(node) if isinstance(node, dict) and "$ref" in node else node
    if not isinstance(node, dict) or depth > 3:
        return None
    if "example" in node:
        return node["example"]
    for key in ("oneOf", "anyOf"):
        if key in node:
            return sample_value(node[key][0], depth + 1)
    t = node.get("type")
    if isinstance(t, list):
        t = next((x for x in t if x != "null"), "null")
    if "enum" in node:
        return node["enum"][0]
    if t == "object":
        props = node.get("properties", {})
        req = node.get("required", list(props))
        out = {}
        for k in props:
            if k in req:
                v = sample_value(props[k], depth + 1)
                if v is not None:
                    out[k] = v
        return out
    if t == "array":
        v = sample_value(node.get("items", {}), depth + 1)
        return [v] if v is not None else []
    if t == "string":
        return {"date-time": "2026-12-25T10:00:00Z", "email": "ada@example.com"}.get(node.get("format"), "string")
    if t == "integer":
        return node.get("minimum", 0) if isinstance(node.get("minimum"), int) else 0
    if t == "number":
        return 0
    if t == "boolean":
        return True
    if t == "null":
        return None
    return None


def op_params(path_item, op):
    out = []
    for p in (path_item.get("parameters") or []) + (op.get("parameters") or []):
        out.append(resolve(p))
    return out


def curl(method, path, params, body_example, content_type):
    url = HOST + path
    lines = [f"curl -X {method} \"{url}\" \\", "  -H \"Authorization: Bearer $TIDERT_KEY\""]
    if any(p["name"] == "Runtime-User" for p in params):
        lines[-1] += " \\"
        lines.append("  -H \"Runtime-User: ada\"")
    if body_example is not None and content_type == "application/json":
        lines[-1] += " \\"
        lines.append("  -H \"Content-Type: application/json\" \\")
        lines.append("  -d '" + json.dumps(body_example, ensure_ascii=False).replace("'", "'\\''") + "'")
    elif content_type and content_type != "application/json":
        lines[-1] += " \\"
        lines.append(f"  -H \"Content-Type: {content_type}\" \\")
        lines.append("  --data-binary @file")
    return "\n".join(lines)


def ts(method, path, body_example, content_type, accept):
    tpl = re.sub(r"\{([^}]+)\}", r"${\1}", path)
    lines = [f"const res = await fetch(`{HOST}{tpl}`, {{", f"  method: \"{method}\","]
    headers = ["Authorization: `Bearer ${key}`"]
    if body_example is not None and content_type == "application/json":
        headers.append("\"Content-Type\": \"application/json\"")
    lines.append("  headers: { " + ", ".join(headers) + " },")
    if body_example is not None and content_type == "application/json":
        lines.append("  body: JSON.stringify(" + json.dumps(body_example, ensure_ascii=False) + "),")
    lines.append("});")
    if accept == "application/json":
        lines.append("const data = await res.json();")
    elif accept == "text/event-stream":
        lines.append("// Read the stream with an EventSource-style reader: one event per frame.")
    return "\n".join(lines)


def errors_of(op):
    out = []
    for status, resp in op.get("responses", {}).items():
        if status.startswith(("4", "5")):
            r = resolve(resp)
            out.append((status, r.get("description", ""), (resp.get("x-error-codes") if isinstance(resp, dict) else None) or r.get("x-error-codes", [])))
    return out


def render_op(path, method, path_item, op):
    m = method.upper()
    title = op.get("summary") or f"{m} {path}"
    out = [f"## {md_text(title)} [#{anchor(op.get('operationId', m + ' ' + path))}]", "", f"<Endpoint method=\"{m}\" path={json.dumps(path)} />", ""]
    if op.get("description"):
        out += [md_text(op["description"]), ""]
    if op.get("security") == []:
        out += ["No key needed.", ""]
    params = op_params(path_item, op)
    for where, label in (("path", "Path parameters"), ("query", "Query parameters"), ("header", "Headers")):
        ps = [p for p in params if p.get("in") == where]
        if not ps:
            continue
        rows = []
        for p in ps:
            sch = p.get("schema", {})
            rows.append({"name": p["name"], "type": type_of(sch), "required": bool(p.get("required")), "description": p.get("description", ""), "default": sch.get("default"), "limits": limits(sch), "link": None})
        out += [f"### {label}", "", type_table(rows)]
    body = op.get("requestBody")
    body_example, body_ct = None, None
    if body:
        content = body.get("content", {})
        for ct, media in content.items():
            body_ct = body_ct or ct
            sch = media.get("schema", {})
            label = "Request body" if len(content) == 1 else f"Request body ({ct})"
            ex = media.get("example")
            if ct == "application/json" and body_example is None:
                body_example = ex if ex is not None else sample_value(sch)
            rows = rows_of(sch)
            name = schema_ref(sch)
            out += [f"### {label}", ""]
            if not body.get("required", False):
                out += ["Optional.", ""]
            if name:
                out += [f"A [{name}]({obj_link(name)}) object.", ""]
            if rows:
                out.append(type_table(rows))
            elif ct != "application/json":
                out += [md_text(sch.get("description", "") or "The raw bytes."), ""]
    ok = [(s, r) for s, r in op.get("responses", {}).items() if s.startswith(("1", "2", "3"))]
    accept = None
    for status, resp in ok:
        r = resolve(resp)
        out += [f"### Response `{status}`", "", md_text(r.get("description", "")), ""]
        for ct, media in (r.get("content") or {}).items():
            accept = accept or ct
            sch = media.get("schema", {})
            if ct != "application/json":
                out += [f"`{ct}`: " + md_text(sch.get("description", "") or ("a stream of server-sent events." if ct == "text/event-stream" else "the raw content.")), ""]
                if ct == "text/event-stream":
                    out += ["Each frame is `event: <name>` and `data: <JSON>`. The names and their fields are on [Events](" + BASE + "/events).", ""]
                continue
            alts = sch.get("oneOf")
            if alts:
                for i, alt in enumerate(alts):
                    name = schema_ref(alt)
                    out += [f"One of: [{name}]({obj_link(name)})" if name else f"Shape {i + 1}:", ""]
            else:
                name = schema_ref(sch)
                if name:
                    out += [f"A [{name}]({obj_link(name)}) object.", ""]
                else:
                    out.append(type_table(rows_of(sch)))
            if "example" in media:
                out += ["```json title=\"Example\"", json.dumps(media["example"], indent=2, ensure_ascii=False), "```", ""]
            if ct == "text/event-stream" and media.get("x-events"):
                out += ["The stream sends [these events](" + BASE + "/events).", ""]
    out += ["### Errors", ""]
    rows = []
    for status, resp in sorted(op.get("responses", {}).items(), key=lambda kv: kv[0]):
        if not str(status).startswith(("4", "5")):
            continue
        for code in resp.get("x-error-codes", []):
            rows.append(f"| `{status}` | `{code}` | {md_text(catalog.get(code, '')).replace('|', '\\|')} |")
    if rows:
        out += ["What this route can send, besides [the errors every route can send](" + BASE + "/errors#every-route):", "", "| Status | `code` | When |", "| --- | --- | --- |"] + rows + [""]
    else:
        out += ["Only [the errors every route can send](" + BASE + "/errors#every-route).", ""]
    if op.get("responses", {}).get("default", {}).get("x-relays-errors"):
        out += ["This route also passes on the errors of the engine that runs the conversation, such as a quota that is reached (`429` with `quota`). They have the same shape.", ""]
    out += ["```bash tab=\"curl\"", curl(m, path, params, body_example, body_ct), "```", "", "```ts tab=\"TypeScript\"", ts(m, path, body_example, body_ct, accept), "```", ""]
    return "\n".join(out)


def page(slug, title, desc, tags):
    ops = []
    for path, item in spec["paths"].items():
        for method, op in item.items():
            if method in ("get", "post", "put", "patch", "delete") and set(op.get("tags", [])) & set(tags):
                order = [t for t in tags].index(next(t for t in op.get("tags", []) if t in tags))
                ops.append((order, path, ["get", "post", "put", "patch", "delete"].index(method), method, item, op))
    ops.sort(key=lambda o: (o[0], o[1], o[2]))
    for o in ops:
        page_of[(o[3], o[1])] = slug
    if not ops:
        return None
    out = ["---", f"title: {title}", f"description: {desc}", "---", "", GENERATED, ""]
    current = None
    for order, path, _, method, item, op in ops:
        tag = tags[order]
        if len(tags) > 1 and tag != current:
            current = tag
        out.append(render_op(path, method, item, op))
    return "\n".join(out)


def objects_page():
    out = ["---", "title: Objects", "description: Every object the API sends or takes, field by field.", "---", "", GENERATED, ""]
    for name in sorted(schemas):
        sch = schemas[name]
        out += [f"## {name} [#{anchor(name)}]", ""]
        if sch.get("description"):
            out += [md_text(sch["description"]), ""]
        rows = rows_of(sch)
        if rows:
            out.append(type_table(rows))
        elif sch.get("oneOf"):
            out += ["One of: " + ", ".join(f"`{type_of(a)}`" for a in sch["oneOf"]), ""]
        else:
            out += [f"Type: `{type_of(sch)}`", ""]
    return "\n".join(out)


def errors_page():
    out = ["---", "title: Errors", "description: Every error code of /v1, what it means and which routes send it.", "---", "", GENERATED, ""]
    out += [md_text("Every error has the same body. Branch on `error.code`, never on `message`, which is a sentence to show a person. `retryable` says whether the same request may work later; on `429` and `503`, `retry_after_seconds` and the `Retry-After` header say when."), ""]
    ex = {"error": {"code": "invalid_request", "message": "message: required, unless attachments are sent", "retryable": False, "trace_id": "tr_8f2c1a9b0d3e4f5a6b7c", "fields": {"message": "required, unless attachments are sent"}}}
    out += ["```json title=\"422\"", json.dumps(ex, indent=2), "```", ""]
    out += ["The fields are those of [Error](" + obj_link("Error") + ").", ""]
    out += ["## Every route [#every-route]", "", "Any route can send these, from the key check, the limits and the `Idempotency-Key`.", "", "| Status | `code` | When |", "| --- | --- | --- |"]
    for status in sorted(common_errors, key=int):
        for code in common_errors[status]:
            out.append(f"| `{status}` | `{code}` | {md_text(catalog.get(code, '')).replace('|', '\\|')} |")
    out.append("")
    used = {}
    for path, item in spec["paths"].items():
        for method, op in item.items():
            if method not in ("get", "post", "put", "patch", "delete"):
                continue
            for status, resp in op.get("responses", {}).items():
                for code in resp.get("x-error-codes", []):
                    used.setdefault(code, []).append((status, method.upper(), path, op.get("operationId", "")))
    out += ["## Every code [#every-code]", "", "Each code, what it means, and the routes that send it besides the ones every route can send.", ""]
    for code in sorted(catalog):
        out += [f"### `{code}` [#{anchor(code)}]", "", md_text(catalog[code]), ""]
        routes = sorted(set(used.get(code, [])))
        if routes:
            for status, m, p, op_id in routes:
                page = page_of.get((m.lower(), p))
                link = f"{BASE}/{page}#{anchor(op_id or m + ' ' + p)}" if page else ""
                out.append(f"- `{status}` [{m} {p.replace('{', '&#123;').replace('}', '&#125;')}]({link})" if link else f"- `{status}` {m} `{p}`")
            out.append("")
    out += ["## Errors inside a turn [#in-a-turn]", "", "A turn that fails does not fail the request that started it: the stream sends an `error` event, and the conversation shows it in `last_error`. Its codes are listed in [the guide](/docs/api/api-your-interface#error-codes-on-the-error-event).", ""]
    return "\n".join(out)


def events_page():
    out = ["---", "title: Events", "description: Every event of the /v1 streams and its fields.", "---", "", GENERATED, ""]
    out += [md_text("The streams of `/v1` are server-sent events. Each frame has `event: <name>` and `data: <JSON>`; the frames of a conversation's own stream also have `id: <seq>`, to resume with `Last-Event-ID`. New events and fields may come in any release, and none is ever removed or renamed: ignore what you do not know."), ""]
    out += ["```text title=\"A turn on the wire\"", "event: turn.started", 'data: {"seq":12,"at":"2026-12-25T10:00:00Z"}', "", "event: text.delta", 'data: {"text":"Your order ships","seq":13,"at":"2026-12-25T10:00:01Z"}', "", "event: turn.ended", 'data: {"status":"done","seq":15,"at":"2026-12-25T10:00:02Z"}', "```", ""]
    out += ["| Event | What it says |", "| --- | --- |"]
    for kind, ref in events.items():
        name = ref_name(ref["$ref"])
        desc = schemas[name].get("description", "").split("\n")[0]
        out.append(f"| [`{kind}`](#{anchor(kind)}) | {md_text(desc).replace('|', '\\|')} |")
    out.append("")
    fields = schemas.get("EventFields")
    if fields:
        out += ["## Fields of every event [#fields-of-every-event]", "", md_text(fields.get("description", "")), "", type_table(rows_of(fields))]
    for kind, ref in events.items():
        name = ref_name(ref["$ref"])
        sch = schemas[name]
        out += [f"## `{kind}` [#{anchor(kind)}]", ""]
        if sch.get("description"):
            out += [md_text(sch["description"]), ""]
        rows = [r for r in rows_of(sch) if r["name"] not in (fields or {}).get("properties", {}) or r["name"] in ("conversation", "agent", "path") and kind.startswith(("agent.", "file."))]
        if rows:
            out.append(type_table(rows))
    return "\n".join(out)


def index_page(made):
    out = ["---", "title: API reference", "description: Every /v1 route, what it takes and what it answers.", "---", "", GENERATED, ""]
    out += [md_text("Every route of `/v1`, generated from the same description the runtime serves at `GET /v1/openapi.json`. The runtime's tests check each answer against it, so what you read here is what you get."), ""]
    out += ["Send your key as `Authorization: Bearer <key>`. A project's secret key (`sk_`) names the user it acts for in the `Runtime-User` header; a client token (`eut_`) is already one user's. Every error has the [Error](" + obj_link("Error") + ") shape; [Errors](" + BASE + "/errors) lists every code.", ""]
    out += ["<Cards>"]
    for slug, title, desc, _ in made:
        out.append(f"  <Card title={json.dumps(title)} href={json.dumps(BASE + '/' + slug)}>{md_text(desc)}</Card>")
    out.append(f"  <Card title=\"Objects\" href={json.dumps(BASE + '/objects')}>Every object, field by field.</Card>")
    out.append(f"  <Card title=\"Events\" href={json.dumps(BASE + '/events')}>Every event of the streams and its fields.</Card>")
    out.append(f"  <Card title=\"Errors\" href={json.dumps(BASE + '/errors')}>Every error code, what it means and who sends it.</Card>")
    out += ["</Cards>", ""]
    return "\n".join(out)


def main():
    if os.path.isdir(DST):
        shutil.rmtree(DST)
    os.makedirs(DST)
    made = []
    for slug, title, desc, tags in PAGES:
        body = page(slug, title, desc, tags)
        if body:
            open(os.path.join(DST, slug + ".mdx"), "w").write(body)
            made.append((slug, title, desc, tags))
    covered = {(p, m) for p, item in spec["paths"].items() for m, op in item.items() if m in ("get", "post", "put", "patch", "delete") and set(op.get("tags", [])) & {t for _, _, _, ts_ in PAGES for t in ts_}}
    missing = [f"{m.upper()} {p}" for p, item in spec["paths"].items() for m in item if m in ("get", "post", "put", "patch", "delete") and (p, m) not in covered]
    if missing:
        sys.exit("routes whose tag has no page: " + ", ".join(missing))
    open(os.path.join(DST, "objects.mdx"), "w").write(objects_page())
    open(os.path.join(DST, "errors.mdx"), "w").write(errors_page())
    open(os.path.join(DST, "events.mdx"), "w").write(events_page())
    open(os.path.join(DST, "index.mdx"), "w").write(index_page(made))
    meta = {"title": "Reference", "pages": ["index"] + [m[0] for m in made] + ["---Shapes---", "objects", "events", "errors"]}
    open(os.path.join(DST, "meta.json"), "w").write(json.dumps(meta, indent=2) + "\n")
    parent = os.path.join(os.path.dirname(DST), "meta.json")
    pm = json.load(open(parent))
    name = os.path.basename(DST)
    if name not in pm["pages"]:
        pm["pages"].append(name)
        open(parent, "w").write(json.dumps(pm, indent=2) + "\n")


main()
