import { useEffect, useState } from "react";
import { SlidersHorizontal, X } from "lucide-react";
import { SearchPicker } from "@/components/admin/SearchPicker";
import { Button } from "@/components/ui/button";
import { useTraceStats } from "@/lib/api/traces";
import { cn } from "@/lib/utils";

const COSTS = [0.05, 0.1, 0.5, 1, 5];
const DURATIONS = [10_000, 30_000, 60_000, 300_000];

const SEARCH_KEYS = ["tool", "tool_failed", "model", "error", "min_cost", "min_duration_ms"] as const;

/** Find traces by what happened inside them: a tool (that failed or not), a model, an error's text, a cost or a duration. */
export function TraceSearchButton({ params, open, onToggle, onClear }: { params: URLSearchParams; open: boolean; onToggle: () => void; onClear: () => void }) {
  const active = SEARCH_KEYS.filter((k) => params.get(k)).length;
  return (
    <div className="flex flex-col gap-1">
      <span aria-hidden className="font-mono text-[10px] uppercase tracking-wider text-muted-foreground">inside</span>
      <div className="flex items-center gap-2">
        <Button type="button" variant={open ? "secondary" : "outline"} onClick={onToggle} className="h-8 shrink-0 whitespace-nowrap px-3 font-mono text-xs font-normal" aria-expanded={open}>
          <SlidersHorizontal className="mr-1.5 h-3.5 w-3.5" /> Search inside traces{active > 0 && <span className="ml-1.5 rounded-full bg-primary/20 px-1.5 text-primary">{active}</span>}
        </Button>
        {active > 0 && (
          <button type="button" onClick={onClear} className="inline-flex items-center gap-1 whitespace-nowrap font-mono text-xs text-muted-foreground hover:text-foreground">
            <X className="h-3 w-3" /> clear
          </button>
        )}
      </div>
    </div>
  );
}

export function TraceSearch({ params, onChange, hours, open }: { params: URLSearchParams; onChange: (key: string, value: string) => void; hours: number; open: boolean }) {
  const stats = useTraceStats(hours);
  const [text, setText] = useState(params.get("error") ?? "");
  useEffect(() => setText(params.get("error") ?? ""), [params]);
  const tool = params.get("tool") ?? "";
  const toolOptions = (stats.data?.tools ?? []).map((t) => ({ value: t.name, label: `${t.name} · ${t.calls} calls${t.errors ? ` · ${t.errors} failed` : ""}` }));
  const modelOptions = (stats.data?.models ?? []).map((m) => ({ value: m.name, label: `${m.name} · ${m.calls} calls` }));

  if (!open) return null;
  return (
    <div className="mb-4">
      {(
        <div className="flex flex-wrap items-end gap-2 rounded-lg border border-border bg-card/60 p-3">
          <SearchPicker label="tool" placeholder="Any tool" options={toolOptions} value={tool} onSelect={(v) => onChange("tool", v)} />
          <div className="flex flex-col gap-1">
            <span aria-hidden className="font-mono text-[10px] uppercase tracking-wider text-muted-foreground">outcome</span>
            <div className="flex overflow-hidden rounded-md border border-input" role="group" aria-label="Tool outcome">
              {[["", "Any"], ["true", "Failed"]].map(([v, l]) => (
                <button key={l} type="button" disabled={!tool} aria-pressed={(params.get("tool_failed") ?? "") === v} onClick={() => onChange("tool_failed", v)} className={cn("h-8 px-3 font-mono text-xs disabled:opacity-40", (params.get("tool_failed") ?? "") === v ? "bg-secondary text-foreground" : "text-muted-foreground hover:text-foreground")}>
                  {l}
                </button>
              ))}
            </div>
          </div>
          <SearchPicker label="model" placeholder="Any model" options={modelOptions} value={params.get("model") ?? ""} onSelect={(v) => onChange("model", v)} />
          <div className="flex flex-col gap-1">
            <label htmlFor="trace-error-text" className="font-mono text-[10px] uppercase tracking-wider text-muted-foreground">error contains</label>
            <input
              id="trace-error-text"
              value={text}
              onChange={(e) => setText(e.target.value)}
              onKeyDown={(e) => e.key === "Enter" && onChange("error", text.trim())}
              onBlur={() => text.trim() !== (params.get("error") ?? "") && onChange("error", text.trim())}
              placeholder="invalid_input, timeout…"
              className="h-8 w-52 rounded-md border border-input bg-background px-2 font-mono text-xs placeholder:text-muted-foreground focus:outline-none focus:ring-1 focus:ring-ring"
            />
          </div>
          <div className="flex flex-col gap-1">
            <label htmlFor="trace-min-cost" className="font-mono text-[10px] uppercase tracking-wider text-muted-foreground">cost at least</label>
            <select id="trace-min-cost" value={params.get("min_cost") ?? ""} onChange={(e) => onChange("min_cost", e.target.value)} className="h-8 rounded-md border border-input bg-background px-2 font-mono text-xs">
              <option value="">Any</option>
              {COSTS.map((c) => <option key={c} value={c}>${c}</option>)}
            </select>
          </div>
          <div className="flex flex-col gap-1">
            <label htmlFor="trace-min-duration" className="font-mono text-[10px] uppercase tracking-wider text-muted-foreground">lasting at least</label>
            <select id="trace-min-duration" value={params.get("min_duration_ms") ?? ""} onChange={(e) => onChange("min_duration_ms", e.target.value)} className="h-8 rounded-md border border-input bg-background px-2 font-mono text-xs">
              <option value="">Any</option>
              {DURATIONS.map((d) => <option key={d} value={d}>{d >= 60_000 ? `${d / 60_000} min` : `${d / 1000} s`}</option>)}
            </select>
          </div>
        </div>
      )}
    </div>
  );
}
