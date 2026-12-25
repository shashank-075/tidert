import { readdirSync, readFileSync, writeFileSync } from "node:fs";
import { dirname, join, relative } from "node:path";
import { fileURLToPath } from "node:url";

const ROOT = join(dirname(fileURLToPath(import.meta.url)), "..");
const DOCS = join(ROOT, "content/docs");
const OUT = join(ROOT, "public");
const SITE = (process.env.DOCS_URL || "https://tidert.dev").replace(/\/+$/, "");

const SITE_TITLE = "TideRT";
const SITE_BLURB =
  "The complete agent backend, ready to plug into your product. One Go " +
  "runtime for agents in production: API and live events, durable sessions, " +
  "end users, MCP tools, human approvals, channels, and a model gateway with " +
  "costs per customer, traces and replays.";

const SECTIONS = [
  ["", "Getting started"],
  ["api", "Developer API"],
  ["gateway", "Model gateway"],
  ["tutorial", "Tutorials"],
  ["language", "Language"],
  ["concepts", "Concepts"],
  ["howtos", "How-tos"],
  ["reference", "Reference"],
  ["deployment", "Deployment"],
  ["examples", "Examples"],
];

function walk(dir) {
  return readdirSync(dir, { withFileTypes: true }).flatMap((e) => {
    const p = join(dir, e.name);
    if (e.isDirectory()) return walk(p);
    return e.name.endsWith(".mdx") ? [relative(DOCS, p)] : [];
  });
}

function parse(rel) {
  const raw = readFileSync(join(DOCS, rel), "utf-8");
  const m = raw.match(/^---\n([\s\S]*?)\n---\n?/);
  const fm = {};
  if (m) {
    for (const line of m[1].split("\n")) {
      const kv = line.match(/^([A-Za-z_]+):\s*(.*)$/);
      if (!kv) continue;
      let v = kv[2].trim();
      if (/^".*"$/.test(v)) v = JSON.parse(v);
      else if (/^'.*'$/.test(v)) v = v.slice(1, -1).replace(/''/g, "'");
      fm[kv[1]] = v;
    }
  }
  return { fm, body: m ? raw.slice(m[0].length) : raw };
}

function urlPath(rel) {
  const segs = rel
    .replace(/\.mdx$/, "")
    .split("/")
    .filter((s) => !/^\(.*\)$/.test(s));
  if (segs[segs.length - 1] === "index") segs.pop();
  return segs.length ? `/docs/${segs.join("/")}` : "/docs";
}

function withoutTags(text) {
  let out = text;
  let before;
  do {
    before = out;
    out = out.replace(/<[^<>]*>/g, "");
  } while (out !== before);
  return out.replace(/[<>]/g, "");
}

function firstSentence(text) {
  const clean = withoutTags(text.replace(/```[\s\S]*?```/g, ""))
    .replace(/^#.*$/gm, "")
    .replace(/!\[[^\]]*\]\([^)]*\)/g, "")
    .replace(/\[([^\]]+)\]\([^)]*\)/g, "$1")
    .replace(/[*_`>#]/g, "")
    .split(/\n\s*\n/)
    .map((p) => p.trim())
    .find((p) => p.length > 0);
  if (!clean) return "";
  const s = clean.replace(/\s+/g, " ").trim();
  const dot = s.search(/[.!?](\s|$)/);
  return (dot === -1 ? s : s.slice(0, dot + 1)).slice(0, 200);
}

const pages = walk(DOCS)
  .map((rel) => {
    const { fm, body } = parse(rel);
    const path = urlPath(rel);
    const top = path.split("/")[2] ?? "";
    return {
      path,
      url: SITE + path,
      title: fm.title || path,
      description: fm.description || firstSentence(body),
      body,
      section: SECTIONS.some(([k]) => k && k === top) ? top : "",
    };
  })
  .sort((a, b) => a.path.localeCompare(b.path));

let idx = `# ${SITE_TITLE}\n\n> ${SITE_BLURB}\n`;
for (const [key, label] of SECTIONS) {
  const list = pages.filter((p) => p.section === key);
  if (!list.length) continue;
  idx += `\n## ${label}\n\n`;
  for (const p of list) idx += `- [${p.title}](${p.url})${p.description ? `: ${p.description}` : ""}\n`;
}
writeFileSync(join(OUT, "llms.txt"), idx, "utf-8");

let full = `# ${SITE_TITLE} documentation\n\n${SITE_BLURB}\n\n> Full text of every documentation page, for LLM context.\n\n`;
for (const p of pages) {
  const body = p.body.includes("{/* Generated from runtime/internal/transport/server/openapi/v1.yaml")
    ? `This page is generated from the API's OpenAPI description. Read that description instead: ${SITE}/docs/api/api-index#machine-readable-endpoints-for-coding-agents, or GET /v1/openapi.json on any runtime.`
    : p.body.trim();
  full += `\n\n${"=".repeat(72)}\n# ${p.title}\nSource: ${p.url}\n${"=".repeat(72)}\n\n${body}\n`;
}
writeFileSync(join(OUT, "llms-full.txt"), full, "utf-8");

console.log(`llms.txt: ${pages.length} pages indexed · llms-full.txt: ${(full.length / 1024).toFixed(0)} KB`);
