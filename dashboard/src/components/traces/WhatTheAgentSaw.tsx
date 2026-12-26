import { useState } from "react";
import { GatewayApiError } from "@/lib/api/client";
import { Paged } from "@/components/admin/Paged";
import { useCallContent } from "@/lib/api/traces";
import { diffMessages, readInput, readOutput, toolExchange } from "@/lib/traces/content";
import { fieldsOf, findToolDef, inferSchema, parseLoose, readToolDefs, shapeOf, validateArgs, type Issue, type ToolDef } from "@/lib/traces/schema";
import { JsonView } from "./JsonView";
import type { Step, Trace } from "@/lib/traces/tree";
import { cn } from "@/lib/utils";

function siblingsModels(trace: Trace, s: Step): Step[] {
  const parent = s.parentId ? trace.steps.get(s.parentId) : undefined;
  return (parent?.children ?? []).filter((c) => c.kind === "model").sort((a, b) => a.start - b.start);
}

const OFF = "Not kept: this gateway does not store what model calls receive and answer (TIDE_GATEWAY_TRACES_CONTENT), or the calls are past the retention.";

function Long({ text, limit = 400, mono }: { text: string; limit?: number; mono?: boolean }) {
  const [all, setAll] = useState(false);
  const long = text.length > limit;
  return (
    <div>
      <p className={cn("whitespace-pre-wrap break-words text-[13px] leading-5", mono && "font-mono text-xs")}>{long && !all ? `${text.slice(0, limit)}…` : text}</p>
      {long && <button type="button" onClick={() => setAll((a) => !a)} className="text-xs text-primary hover:underline">{all ? "Show less" : `Show all (${text.length.toLocaleString()} characters)`}</button>}
    </div>
  );
}

function pretty(args: string): string {
  try {
    return JSON.stringify(JSON.parse(args), null, 2);
  } catch {
    return args;
  }
}

/** A tool's arguments, as the model asked for them, and the result the model then received. */
export function ToolExchange({ trace, step, defaultOpen = false }: { trace: Trace; step: Step; defaultOpen?: boolean }) {
  const [open, setOpen] = useState(defaultOpen);
  const models = siblingsModels(trace, step);
  const request = [...models].reverse().find((m) => m.start <= step.start);
  const next = models.find((m) => m.start >= step.end - 1);
  const req = useCallContent(trace.id, request?.id ?? "", open && !!request);
  const nxt = useCallContent(trace.id, next?.id ?? "", open && !!next);
  if (!request) return null;
  if (!open) return <button type="button" onClick={() => setOpen(true)} className="text-[12.5px] text-primary hover:underline">Show its schema, its arguments and the result the model received</button>;
  if (req.isLoading || (next && nxt.isLoading)) return <p className="text-[12.5px] text-muted-foreground">Loading…</p>;
  if (req.error instanceof GatewayApiError && req.error.status === 404) return <p className="text-[12.5px] italic text-muted-foreground">{OFF}</p>;
  const callId = String(Object.entries(step.attributes).find(([k]) => k.endsWith("tool.call_id"))?.[1] ?? "");
  const ex = toolExchange(readOutput(req.data?.output ?? ""), nxt.data ? readInput(nxt.data.input)?.messages ?? null : null, callId, step.detail || step.label);
  const def = findToolDef(readToolDefs(req.data?.input ?? ""), step.detail || step.label);
  const issues = ex.args != null && def ? validateArgs(ex.args, def.parameters) : [];
  return <ToolCallTabs def={def} issues={issues} args={ex.args} result={ex.result} hasNext={!!next} />;
}

const KIND = { added: "text-success", changed: "text-warning", removed: "text-destructive" } as const;

/** What the user asked an agent in this turn and what the agent answered last, read from its first and last model calls. */
export function AgentExchange({ trace, step }: { trace: Trace; step: Step }) {
  const models = step.children.filter((c) => c.kind === "model").sort((a, b) => a.start - b.start);
  const first = models[0];
  const last = models[models.length - 1];
  const a = useCallContent(trace.id, first?.id ?? "", !!first);
  const b = useCallContent(trace.id, last?.id ?? "", !!last);
  if (!first) return <p className="text-[13px] text-muted-foreground">This agent made no model call.</p>;
  if (a.isLoading || b.isLoading) return <p className="text-[13px] text-muted-foreground">Loading…</p>;
  if ((a.error instanceof GatewayApiError && a.error.status === 404) || (b.error instanceof GatewayApiError && b.error.status === 404)) return <p className="text-[13px] italic text-muted-foreground">{OFF}</p>;
  const asked = [...(readInput(a.data?.input ?? "")?.messages ?? [])].reverse().find((m) => m.role === "user" && m.text);
  const answered = readOutput(b.data?.output ?? "").find((m) => m.text);
  return (
    <ol className="space-y-2">
      {asked && <Turn who={step.parentId ? "Task" : "User"} text={asked.text} tone="user" />}
      {answered && <Turn who={step.label} text={answered.text} tone="agent" />}
    </ol>
  );
}

function Turn({ who, text, tone }: { who: string; text: string; tone: "user" | "agent" }) {
  return (
    <li className={cn("rounded-lg px-3 py-2.5", tone === "user" ? "bg-muted/70" : "border border-border")}>
      <div className="mb-1 text-xs font-medium text-muted-foreground">{who}</div>
      <Long text={text} limit={700} />
    </li>
  );
}

/** What changed in the messages this agent's model received since its previous call: what was added, shortened, rewritten or dropped. */
export function ContextDiff({ trace, step }: { trace: Trace; step: Step }) {
  const [open, setOpen] = useState(false);
  const models = siblingsModels(trace, step);
  const i = models.findIndex((m) => m.id === step.id);
  const prev = i > 0 ? models[i - 1] : undefined;
  const a = useCallContent(trace.id, prev?.id ?? "", open && !!prev);
  const b = useCallContent(trace.id, step.id, open);
  if (!prev) return <p className="text-[12.5px] text-muted-foreground">This is the agent's first model call in this turn.</p>;
  if (!open) return <button type="button" onClick={() => setOpen(true)} className="text-[12.5px] text-primary hover:underline">Show what changed since the agent's previous call</button>;
  if (a.isLoading || b.isLoading) return <p className="text-[12.5px] text-muted-foreground">Loading…</p>;
  if ((a.error instanceof GatewayApiError && a.error.status === 404) || (b.error instanceof GatewayApiError && b.error.status === 404)) return <p className="text-[12.5px] italic text-muted-foreground">{OFF}</p>;
  const before = readInput(a.data?.input ?? "")?.messages ?? [];
  const after = readInput(b.data?.input ?? "")?.messages ?? [];
  const d = diffMessages(before, after);
  const count = (k: string) => d.changes.filter((c) => c.kind === k).length;
  return (
    <div className="space-y-2">
      <p className="text-[12px] text-muted-foreground">
        {d.kept} message{d.kept === 1 ? "" : "s"} unchanged · <span className={KIND.added}>{count("added")} added</span> · <span className={KIND.changed}>{count("changed")} changed</span> · <span className={KIND.removed}>{count("removed")} removed</span>
      </p>
      <ol className="max-h-72 space-y-1.5 overflow-y-auto pr-1">
        {d.changes.map((c) => (
          <li key={`${c.kind}${c.index}`} className="rounded-md border border-border bg-background/50 px-2.5 py-2">
            <div className="mb-1 flex items-center gap-2 text-xs font-medium">
              <span className={KIND[c.kind]}>{c.kind === "changed" && c.after < c.before ? "shortened" : c.kind}</span>
              <span className="text-muted-foreground">#{c.index + 1} {c.role}</span>
              <span className="ml-auto normal-case tracking-normal text-muted-foreground">
                {c.kind === "added" ? `${c.after.toLocaleString()} chars` : c.kind === "removed" ? `${c.before.toLocaleString()} chars` : `${c.before.toLocaleString()} → ${c.after.toLocaleString()} chars`}
              </span>
            </div>
            {c.text && <Long text={c.text} limit={240} />}
          </li>
        ))}
      </ol>
    </div>
  );
}

/** The tool as the model saw it: what it is for, and each parameter with its type, whether it is required and what it means. */
function ToolSchema({ def, issues }: { def: ToolDef | undefined; issues: Issue[] }) {
  if (!def) return <p className="text-[12px] text-muted-foreground">This tool was not among the tools the model was offered in this call.</p>;
  const fields = fieldsOf(def.parameters);
  const flagged = new Set(issues.map((i) => i.path));
  return (
    <div>
      <div className="mb-0.5 text-xs text-muted-foreground">{fields.filter((f) => f.depth === 0).length} parameters</div>
      {fields.length > 0 ? (
        <Paged rows={fields}>{(page) => (
        <table className="mt-1.5 w-full text-xs">
          <tbody>
            {page.map((f) => (
              <tr key={f.path} className={cn("border-t border-border/60 align-top", flagged.has(f.path) && "bg-destructive/10")}>
                <td className="py-1 pr-2 font-mono" style={{ paddingLeft: f.depth * 12 }}>
                  {f.path.split(".").pop()}
                  {f.required && <span className="ml-1 text-destructive" title="required">*</span>}
                </td>
                <td className="whitespace-nowrap py-1 pr-2 font-mono text-info">{f.enum ? f.enum.map((e) => JSON.stringify(e)).join(" | ") : f.type}</td>
                <td className="py-1 text-muted-foreground">{f.description}</td>
              </tr>
            ))}
          </tbody>
        </table>
        )}</Paged>
      ) : (
        <p className="text-[12px] text-muted-foreground">No parameters.</p>
      )}
    </div>
  );
}

/** The structure of a JSON result, key by key, so a missing or empty field shows at a glance. */
function ResultShape({ text, open: always }: { text: string; open?: boolean }) {
  const [opened, setOpen] = useState(false);
  const open = always || opened;
  const shape = shapeOf(text);
  if (!shape?.length) return null;
  if (!open) return <button type="button" onClick={() => setOpen(true)} className="mt-1 text-xs text-primary hover:underline">Show the result's structure ({shape.length} fields)</button>;
  return (
    <Paged rows={shape}>{(page) => (
    <table className="mt-1.5 w-full text-xs">
      <tbody>
        {page.map((f, n) => (
          <tr key={n} className="border-t border-border/60 align-top">
            <td className="py-1 pr-2 font-mono" style={{ paddingLeft: f.depth * 12 }}>{f.path.split(".").pop()}</td>
            <td className="whitespace-nowrap py-1 pr-2 font-mono text-info">{f.type}</td>
            <td className={cn("break-all py-1 font-mono", f.sample === "null" || f.sample === '""' ? "text-warning" : "text-muted-foreground")}>{f.sample}</td>
          </tr>
        ))}
      </tbody>
    </table>
    )}</Paged>
  );
}

type Tab = "call" | "schema";

function Toggle<T extends string>({ value, options, onChange, label }: { value: T; options: [T, string][]; onChange: (v: T) => void; label: string }) {
  return (
    <span role="radiogroup" aria-label={label} className="inline-flex rounded-md border border-border p-0.5 text-xs">
      {options.map(([v, text]) => (
        <button key={v} type="button" role="radio" aria-checked={value === v} onClick={() => onChange(v)} className={cn("rounded-md px-1.5 py-px", value === v ? "bg-muted text-foreground" : "text-muted-foreground hover:text-foreground")}>{text}</button>
      ))}
    </span>
  );
}

function valueAt(root: unknown, path: string): { found: boolean; value?: unknown } {
  if (path.includes("[]")) return { found: false };
  let cur: unknown = root;
  for (const k of path.split(".")) {
    if (cur === null || typeof cur !== "object" || !(k in (cur as Record<string, unknown>))) return { found: false };
    cur = (cur as Record<string, unknown>)[k];
  }
  return { found: true, value: cur };
}

function short(v: unknown): string {
  const t = typeof v === "string" ? JSON.stringify(v) : JSON.stringify(v) ?? "";
  return t.length > 80 ? `${t.slice(0, 80)}…` : t;
}

/** A tool call as three views, like a trace viewer's run panel: what went in, what came out, and the contract between them. */
function ToolCallTabs({ def, issues, args, result, hasNext }: { def: ToolDef | undefined; issues: Issue[]; args?: string; result?: string; hasNext: boolean }) {
  const [tab, setTab] = useState<Tab>("call");
  const [inView, setInView] = useState<"json" | "table">("json");
  const [outView, setOutView] = useState<"json" | "text" | "shape">("json");
  const [schemaView, setSchemaView] = useState<"table" | "json">("table");
  let parsedArgs: unknown;
  let argsOk = false;
  try {
    parsedArgs = args != null ? JSON.parse(args || "{}") : undefined;
    argsOk = args != null;
  } catch {
    parsedArgs = args;
  }
  const parsedResult = result != null ? parseLoose(result) : undefined;
  const resultIsJson = result != null && parsedResult !== result;
  const outEffective = !resultIsJson && outView !== "text" ? "text" : outView;
  const flagged = new Set(issues.map((i) => i.path));
  const bad = issues.some((i) => i.kind !== "unknown");
  const fields = fieldsOf(def?.parameters ?? null);
  const tabs: [Tab, string][] = [["call", "Call"], ["schema", "Schema"]];
  return (
    <div className="space-y-2">
      <div role="tablist" aria-label="Tool call" className="flex items-center gap-3 border-b border-border text-[12px]">
        {tabs.map(([t, text]) => (
          <button key={t} type="button" role="tab" aria-selected={tab === t} onClick={() => setTab(t)} className={cn("-mb-px border-b-2 px-0.5 pb-1", tab === t ? "border-primary text-foreground" : "border-transparent text-muted-foreground hover:text-foreground")}>
            {text}
            {t === "call" && def && args != null && <span className={cn("ml-1 inline-block h-1.5 w-1.5 rounded-full align-middle", bad ? "bg-destructive" : "bg-success")} />}
          </button>
        ))}
      </div>

      {tab === "call" && (
        <div className="space-y-1.5">
          <div className="flex items-center justify-between gap-2">
            <span className="text-xs text-muted-foreground">
              Arguments the model sent
              {def && args != null && (bad ? <span className="ml-2 rounded-md border border-destructive/40 px-1.5 text-xs text-destructive">do not match the schema</span> : <span className="ml-2 rounded-md border border-success/40 px-1.5 text-xs text-success">match the schema</span>)}
            </span>
            {args != null && <Toggle<"json" | "table"> label="Input view" value={inView} onChange={setInView} options={[["json", "JSON"], ["table", "Table"]]} />}
          </div>
          {args == null ? (
            <p className="text-[12px] text-muted-foreground">Not found in the model's answer.</p>
          ) : inView === "json" ? (
            argsOk ? <JsonView value={parsedArgs} label="Input" openDepth={4} /> : <pre className="whitespace-pre-wrap break-all rounded-md bg-muted/60 p-2 font-mono text-xs">{args}</pre>
          ) : fields.length ? (
            <Paged rows={fields}>{(page) => (
              <table className="w-full text-xs">
                <thead className="text-left text-muted-foreground"><tr><th className="py-1 pr-2 font-normal">Parameter</th><th className="py-1 pr-2 font-normal">Type</th><th className="py-1 font-normal">Sent</th></tr></thead>
                <tbody>
                  {page.map((f) => {
                    const v = valueAt(parsedArgs, f.path);
                    return (
                      <tr key={f.path} className={cn("border-t border-border/60 align-top", flagged.has(f.path) && "bg-destructive/10")}>
                        <td className="py-1 pr-2 font-mono" style={{ paddingLeft: f.depth * 12 }}>{f.path.split(".").pop()}{f.required && <span className="ml-1 text-destructive" title="required">*</span>}</td>
                        <td className="whitespace-nowrap py-1 pr-2 font-mono text-info">{f.enum ? f.enum.map((e) => JSON.stringify(e)).join(" | ") : f.type}</td>
                        <td className={cn("break-all py-1 font-mono", v.found ? "" : "text-muted-foreground")}>{v.found ? short(v.value) : "—"}</td>
                      </tr>
                    );
                  })}
                </tbody>
              </table>
            )}</Paged>
          ) : (
            <p className="text-[12px] text-muted-foreground">No schema to lay the arguments against.</p>
          )}
          {issues.length > 0 && (
            <ul className="space-y-0.5">
              {issues.map((i, n) => <li key={n} className={cn("text-[12px]", i.kind === "unknown" ? "text-warning" : "text-destructive")}>• {i.message}</li>)}
            </ul>
          )}
        </div>
      )}

      {tab === "call" && (
        <div className="space-y-1.5 pt-2">
          <div className="flex items-center justify-between gap-2">
            <span className="text-xs text-muted-foreground">Result the model received{result != null ? ` · ${result.length.toLocaleString()} characters` : ""}</span>
            {result != null && resultIsJson && <Toggle<"json" | "text" | "shape"> label="Output view" value={outEffective} onChange={setOutView} options={[["json", "JSON"], ["text", "Text"], ["shape", "Structure"]]} />}
          </div>
          {result == null ? (
            <p className="text-[12px] text-muted-foreground">{hasNext ? "Not found in the next call's messages." : "No later model call in this turn."}</p>
          ) : outEffective === "json" ? (
            <JsonView value={parsedResult} label="Output" openDepth={4} />
          ) : outEffective === "shape" ? (
            <ResultShape text={result} open />
          ) : (
            <Long text={result} mono />
          )}
        </div>
      )}

      {tab === "schema" && (
        <div className="space-y-3">
          {!def ? (
            <p className="text-[12px] text-muted-foreground">This tool was not among the tools the model was offered in this call.</p>
          ) : (
            <>
              <div>
                <div className="mb-0.5 text-xs text-muted-foreground">Description the model saw</div>
                {def.description ? <Long text={def.description} limit={300} /> : <p className="text-[12px] italic text-muted-foreground">No description.</p>}
              </div>
              <div className="space-y-1">
                <div className="flex items-center justify-between gap-2">
                  <span className="text-xs text-muted-foreground">Input schema</span>
                  <Toggle<"table" | "json"> label="Input schema view" value={schemaView} onChange={setSchemaView} options={[["table", "Table"], ["json", "JSON"]]} />
                </div>
                {schemaView === "json" ? <JsonView value={def.parameters ?? {}} label="Input schema" openDepth={3} /> : <ToolSchema def={def} issues={issues} />}
              </div>
              <div className="space-y-1">
                <div className="text-xs text-muted-foreground">
                  Output schema
                  <span className="ml-1.5">{def.output ? "· declared by the tool" : resultIsJson ? "· not declared by the tool, inferred from this result" : "· not declared by the tool"}</span>
                </div>
                {def.output ? <JsonView value={def.output} label="Output schema" openDepth={3} /> : resultIsJson ? <JsonView value={inferSchema(parsedResult)} label="Output schema" openDepth={3} /> : <p className="text-[12px] text-muted-foreground">The result is plain text.</p>}
              </div>
            </>
          )}
        </div>
      )}
    </div>
  );
}
