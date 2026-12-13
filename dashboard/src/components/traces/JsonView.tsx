import { useState } from "react";
import { Check, ChevronRight, Copy } from "lucide-react";
import { cn } from "@/lib/utils";
import { parseLoose } from "@/lib/traces/schema";

type Props = { value: unknown; openDepth?: number; className?: string; label?: string };

/** A JSON value as a tree: objects and arrays fold, strings that hold JSON unfold as data, and the whole value copies. */
export function JsonView({ value, openDepth = 2, className, label }: Props) {
  const [copied, setCopied] = useState(false);
  const copy = () => {
    void navigator.clipboard?.writeText(JSON.stringify(value, null, 2));
    setCopied(true);
    setTimeout(() => setCopied(false), 1200);
  };
  return (
    <div className={cn("relative rounded-md border border-border bg-muted/40", className)} role="tree" aria-label={label ?? "JSON"}>
      <button type="button" onClick={copy} aria-label="Copy JSON" className="absolute right-1.5 top-1.5 grid h-6 w-6 place-items-center rounded text-muted-foreground hover:bg-muted hover:text-foreground">
        {copied ? <Check className="h-3.5 w-3.5" /> : <Copy className="h-3.5 w-3.5" />}
      </button>
      <div className="max-h-96 overflow-auto p-2 pr-8 font-mono text-[11.5px] leading-[18px]">
        <Node value={value} depth={0} openDepth={openDepth} last />
      </div>
    </div>
  );
}

function Node({ name, value, depth, openDepth, last }: { name?: string; value: unknown; depth: number; openDepth: number; last: boolean }) {
  const parsed = parseLoose(value);
  const fromString = parsed !== value;
  const [open, setOpen] = useState(depth < openDepth);
  const key = name !== undefined && <span className="text-sky-300/90">{JSON.stringify(name)}<span className="text-muted-foreground">: </span></span>;
  const comma = last ? "" : ",";
  if (parsed !== null && typeof parsed === "object") {
    const entries = Array.isArray(parsed) ? parsed.map((v, i) => [String(i), v] as const) : Object.entries(parsed as Record<string, unknown>);
    const [o, c] = Array.isArray(parsed) ? ["[", "]"] : ["{", "}"];
    const count = `${entries.length} ${Array.isArray(parsed) ? (entries.length === 1 ? "item" : "items") : entries.length === 1 ? "key" : "keys"}`;
    if (!entries.length) return <div role="treeitem" aria-selected={false}>{key}<span className="text-muted-foreground">{o}{c}</span>{comma}</div>;
    return (
      <div role="treeitem" aria-expanded={open} aria-selected={false}>
        <button type="button" onClick={() => setOpen((x) => !x)} className="-ml-3.5 inline-flex items-center text-left hover:text-foreground">
          <ChevronRight className={cn("h-3 w-3 flex-none text-muted-foreground transition-transform", open && "rotate-90")} />
          <span className="ml-0.5">{key}<span className="text-muted-foreground">{o}</span></span>
        </button>
        {fromString && <span className="ml-1 rounded border border-border px-1 text-[10px] text-muted-foreground" title="This value is a string that holds JSON">JSON string</span>}
        {open ? (
          <>
            <div role="group" className="ml-[7px] border-l border-border/70 pl-4">
              {entries.map(([k, v], i) => <Node key={k} name={Array.isArray(parsed) ? undefined : k} value={v} depth={depth + 1} openDepth={openDepth} last={i === entries.length - 1} />)}
            </div>
            <span className="text-muted-foreground">{c}</span>{comma}
          </>
        ) : (
          <>
            <button type="button" onClick={() => setOpen(true)} className="mx-1 rounded bg-muted px-1 text-[10.5px] text-muted-foreground hover:text-foreground">{count}</button>
            <span className="text-muted-foreground">{c}</span>{comma}
          </>
        )}
      </div>
    );
  }
  return <div role="treeitem" aria-selected={false} className="break-all">{key}<Scalar value={parsed} />{comma}</div>;
}

function Scalar({ value }: { value: unknown }) {
  const [all, setAll] = useState(false);
  if (typeof value === "string") {
    const long = value.length > 280;
    const shown = long && !all ? `${value.slice(0, 280)}…` : value;
    return (
      <>
        <span className="whitespace-pre-wrap text-emerald-300/90">{JSON.stringify(shown)}</span>
        {long && <button type="button" onClick={() => setAll((a) => !a)} className="ml-1 text-[10.5px] text-primary hover:underline">{all ? "less" : `+${(value.length - 280).toLocaleString()} chars`}</button>}
      </>
    );
  }
  if (typeof value === "number") return <span className="text-amber-300/90">{String(value)}</span>;
  if (typeof value === "boolean") return <span className="text-violet-300/90">{String(value)}</span>;
  return <span className="text-muted-foreground">null</span>;
}
