export type JsonSchema = {
  type?: string | string[];
  description?: string;
  properties?: Record<string, JsonSchema>;
  required?: string[];
  items?: JsonSchema;
  enum?: unknown[];
  additionalProperties?: boolean | JsonSchema;
  anyOf?: JsonSchema[];
  oneOf?: JsonSchema[];
  format?: string;
  minimum?: number;
  maximum?: number;
  minLength?: number;
  maxLength?: number;
  default?: unknown;
};

export type ToolDef = { name: string; description: string; parameters: JsonSchema | null; output: JsonSchema | null };

export type Field = { path: string; type: string; required: boolean; description: string; enum?: unknown[]; depth: number };

export type Issue = { path: string; kind: "missing" | "type" | "unknown" | "enum" | "range" | "unparsable"; message: string };

type RawTool = {
  type?: string;
  name?: string;
  description?: string;
  parameters?: JsonSchema;
  input_schema?: JsonSchema;
  output_schema?: JsonSchema;
  outputSchema?: JsonSchema;
  function?: { name?: string; description?: string; parameters?: JsonSchema; output_schema?: JsonSchema; outputSchema?: JsonSchema };
};

/** The tools a model call offered, as the model received them. */
export function readToolDefs(raw: string): ToolDef[] {
  try {
    const body = JSON.parse(raw);
    if (!Array.isArray(body?.tools)) return [];
    return body.tools.map((t: RawTool) => ({
      name: t.function?.name ?? t.name ?? "",
      description: t.function?.description ?? t.description ?? "",
      parameters: t.function?.parameters ?? t.parameters ?? t.input_schema ?? null,
      output: t.function?.output_schema ?? t.function?.outputSchema ?? t.output_schema ?? t.outputSchema ?? null,
    })).filter((t: ToolDef) => t.name);
  } catch {
    return [];
  }
}

const norm = (n: string) => n.toLowerCase().replace(/[^a-z0-9]+/g, "_");

/** The definition matching a tool step, whatever separator the runtime and the model each use for its module prefix. */
export function findToolDef(defs: ToolDef[], name: string): ToolDef | undefined {
  const n = norm(name);
  return defs.find((d) => norm(d.name) === n) ?? defs.find((d) => n.endsWith(`_${norm(d.name)}`) || norm(d.name).endsWith(`_${n}`));
}

function typeName(s: JsonSchema | undefined): string {
  if (!s) return "any";
  if (s.enum) return "enum";
  const alts = s.anyOf ?? s.oneOf;
  if (alts) return alts.map(typeName).join(" | ");
  const t = Array.isArray(s.type) ? s.type.join(" | ") : s.type ?? (s.properties ? "object" : "any");
  if (t === "array") return `${typeName(s.items)}[]`;
  return t;
}

/** Every parameter of a schema, nested ones indented under their parent. */
export function fieldsOf(s: JsonSchema | null, prefix = "", depth = 0): Field[] {
  if (!s?.properties) return [];
  const out: Field[] = [];
  for (const [k, v] of Object.entries(s.properties)) {
    const path = prefix ? `${prefix}.${k}` : k;
    out.push({ path, type: typeName(v), required: (s.required ?? []).includes(k), description: v.description ?? "", enum: v.enum, depth });
    if (v.properties) out.push(...fieldsOf(v, path, depth + 1));
    if (v.items?.properties) out.push(...fieldsOf(v.items, `${path}[]`, depth + 1));
  }
  return out;
}

function kindOf(v: unknown): string {
  if (v === null) return "null";
  if (Array.isArray(v)) return "array";
  if (typeof v === "number") return Number.isInteger(v) ? "integer" : "number";
  return typeof v;
}

function fits(v: unknown, t: string): boolean {
  const k = kindOf(v);
  return t === k || (t === "number" && k === "integer");
}

function check(v: unknown, s: JsonSchema | undefined, path: string, out: Issue[]) {
  if (!s) return;
  const alts = s.anyOf ?? s.oneOf;
  if (alts) {
    if (!alts.some((a) => { const sub: Issue[] = []; check(v, a, path, sub); return sub.length === 0; })) out.push({ path, kind: "type", message: `${path || "the arguments"} matches none of ${typeName(s)}` });
    return;
  }
  const types = Array.isArray(s.type) ? s.type : s.type ? [s.type] : [];
  if (types.length && !types.some((t) => fits(v, t))) {
    out.push({ path, kind: "type", message: `${path || "the arguments"} is ${kindOf(v)}, the schema asks for ${types.join(" or ")}` });
    return;
  }
  if (s.enum && !s.enum.some((e) => JSON.stringify(e) === JSON.stringify(v))) out.push({ path, kind: "enum", message: `${path} is ${JSON.stringify(v)}, not one of ${s.enum.map((e) => JSON.stringify(e)).join(", ")}` });
  if (typeof v === "number" && ((s.minimum != null && v < s.minimum) || (s.maximum != null && v > s.maximum))) out.push({ path, kind: "range", message: `${path} is ${v}, outside ${s.minimum ?? "−∞"}…${s.maximum ?? "∞"}` });
  if (typeof v === "string" && ((s.minLength != null && v.length < s.minLength) || (s.maxLength != null && v.length > s.maxLength))) out.push({ path, kind: "range", message: `${path} has ${v.length} characters, the schema allows ${s.minLength ?? 0}…${s.maxLength ?? "∞"}` });
  if (kindOf(v) === "object" && (s.properties || s.required)) {
    const o = v as Record<string, unknown>;
    for (const r of s.required ?? []) if (!(r in o) || o[r] === undefined) out.push({ path: path ? `${path}.${r}` : r, kind: "missing", message: `${path ? `${path}.${r}` : r} is required and was not sent` });
    for (const [k, val] of Object.entries(o)) {
      const sub = s.properties?.[k];
      const p = path ? `${path}.${k}` : k;
      if (sub) check(val, sub, p, out);
      else if (s.additionalProperties === false) out.push({ path: p, kind: "unknown", message: `${p} is not a parameter of this tool` });
      else if (s.properties && s.additionalProperties === undefined) out.push({ path: p, kind: "unknown", message: `${p} is not in the schema` });
    }
  }
  if (Array.isArray(v) && s.items) v.forEach((x, i) => check(x, s.items, `${path}[${i}]`, out));
}

/** Where the arguments the model sent do not fit the schema it was given. */
export function validateArgs(args: string, schema: JsonSchema | null): Issue[] {
  let v: unknown;
  try {
    v = args.trim() ? JSON.parse(args) : {};
  } catch {
    return [{ path: "", kind: "unparsable", message: "The arguments are not valid JSON" }];
  }
  if (!schema) return [];
  const out: Issue[] = [];
  check(v, schema, "", out);
  return out;
}

export type Shape = { path: string; type: string; sample: string; depth: number };

/** The structure of a JSON result: each key, its type and a sample of its value, arrays read from their first item. */
export function shapeOf(text: string, limit = 60): Shape[] | null {
  let v: unknown;
  try {
    v = JSON.parse(text);
  } catch {
    return null;
  }
  if (v === null || typeof v !== "object") return null;
  const out: Shape[] = [];
  const walk = (x: unknown, path: string, depth: number) => {
    if (out.length >= limit) return;
    if (Array.isArray(x)) {
      out.push({ path: path || "(root)", type: `array of ${x.length}`, sample: "", depth });
      if (x.length && typeof x[0] === "object" && x[0] !== null) walk(x[0], `${path}[]`, depth + 1);
      return;
    }
    if (x && typeof x === "object") {
      if (path && !path.endsWith("[]")) out.push({ path, type: "object", sample: "", depth });
      for (const [k, val] of Object.entries(x as Record<string, unknown>)) walk(val, path ? `${path}.${k}` : k, path ? depth + 1 : depth);
      return;
    }
    const s = JSON.stringify(x) ?? "";
    out.push({ path, type: kindOf(x), sample: s.length > 48 ? `${s.slice(0, 48)}…` : s, depth });
  };
  walk(v, "", 0);
  return out;
}

/** A JSON Schema that describes a value, for a tool that declares no output schema: arrays from their first item. */
export function inferSchema(v: unknown): JsonSchema {
  if (v === null) return { type: "null" };
  if (Array.isArray(v)) return v.length ? { type: "array", items: inferSchema(v[0]) } : { type: "array" };
  if (typeof v === "object") {
    const o = v as Record<string, unknown>;
    return { type: "object", properties: Object.fromEntries(Object.entries(o).map(([k, x]) => [k, inferSchema(x)])), required: Object.keys(o) };
  }
  if (typeof v === "number") return { type: Number.isInteger(v) ? "integer" : "number" };
  return { type: typeof v };
}

/** Parses a string that holds JSON, so a tool result wrapped in a string reads as data. */
export function parseLoose(v: unknown): unknown {
  if (typeof v !== "string") return v;
  const t = v.trim();
  if (!(t.startsWith("{") || t.startsWith("["))) return v;
  try {
    return JSON.parse(t);
  } catch {
    return v;
  }
}
