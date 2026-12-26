import { cn } from "@/lib/utils";
import { agentColor, tok } from "@/lib/traces/format";
import { contextAt, type ContextGrowth } from "@/lib/traces/context";

/** Each agent's context at the replay's current moment, against its model's window: sub-agents have their own. */
export function ContextLanes({ growth, now, windowOf, colors }: { growth: ContextGrowth; now: number; windowOf?: (model: string) => number | undefined; colors?: Map<string, string> }) {
  if (!growth.agents.length) return null;
  const peak = Math.max(...growth.agents.flatMap((a) => a.points.map((p) => p.tokens)), 1);
  return (
    <section aria-label="Context per agent" className="border-b border-border px-3 py-2.5">
      <div className="mb-2 flex items-baseline justify-between text-xs text-muted-foreground">
        <span className="font-medium text-foreground">Context per agent</span>
        <span>what each agent's next model call receives; sub-agents have their own</span>
      </div>
      <ul className="grid max-h-48 gap-x-6 gap-y-1.5 overflow-y-auto pr-1 md:grid-cols-2">
        {growth.agents.map((a) => {
          const p = contextAt(a, now);
          const w = windowOf?.(a.model);
          const scale = w && w > 0 ? w : peak;
          const color = colors?.get(a.label.replace(/ #\d+$/, "")) ?? agentColor(a.label.replace(/ #\d+$/, ""));
          return (
            <li key={a.agentId} className={cn("grid grid-cols-[minmax(0,9rem)_minmax(0,1fr)_auto] items-center gap-2 text-xs", !p && "opacity-40")}>
              <span className="truncate font-medium" title={a.label}>{a.label}</span>
              <span className="relative h-2 overflow-hidden rounded-full bg-muted">
                <i className="absolute inset-y-0 left-0 rounded-full transition-[width] duration-300" style={{ width: `${p ? Math.min((p.tokens / scale) * 100, 100) : 0}%`, background: color }} />
              </span>
              <span className="w-36 text-right tabular-nums">
                {p ? tok(p.tokens) : "—"}
                {w ? <span className="text-muted-foreground"> / {tok(w)}</span> : null}
                {p && p.added !== 0 && <span className={cn("ml-1.5", p.added < 0 ? "text-destructive" : "text-info")}>{p.added > 0 ? "+" : "−"}{tok(Math.abs(p.added))}</span>}
              </span>
            </li>
          );
        })}
      </ul>
    </section>
  );
}
