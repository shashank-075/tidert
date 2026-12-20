import { existsSync, readdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";

const out = process.argv[2];
if (!out) {
  console.error("usage: third-party-licenses.mjs <output file>");
  process.exit(2);
}

const { packages } = JSON.parse(readFileSync("package-lock.json", "utf8"));
const parts = ["npm packages the dashboard is built from, each under its own licence."];
let count = 0;
for (const [path, info] of Object.entries(packages)) {
  if (!path || info.dev || !existsSync(path)) continue;
  const manifest = JSON.parse(readFileSync(join(path, "package.json"), "utf8"));
  const texts = readdirSync(path)
    .filter((f) => /^(licen[cs]e|copying|notice)/i.test(f))
    .map((f) => readFileSync(join(path, f), "utf8").trim());
  parts.push(
    "=".repeat(64) + `\n${manifest.name} ${manifest.version} (${manifest.license ?? "see below"})`,
    ...(texts.length ? texts : [`No licence file in the package. ${manifest.homepage ?? ""}`.trim()]),
  );
  count++;
}
writeFileSync(out, parts.join("\n\n") + "\n");
console.log(`${out}: ${count} packages`);
