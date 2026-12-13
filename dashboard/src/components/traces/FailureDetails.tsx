import { useState } from "react";
import { Check, Copy, Wrench } from "lucide-react";
import { agentOfStep, explainFailure, failedUnder } from "@/lib/traces/failures";
import { dur } from "@/lib/traces/format";
import type { Step, Trace } from "@/lib/traces/tree";

const SOURCE: Record<string, string> = { tool: "The tool answered with an error", tool_result: "The tool reported success, but its result is an error", interrupted: "The turn was interrupted", model: "The model provider refused the call", agent: "The agent stopped on an error", runtime: "The runtime raised an error", unknown: "Failed" };

/** Why this step failed: the code, the whole message, what the provider said and the fix the tool suggests. */
export function FailureDetails({ step }: { step: Step }) {
  const f = explainFailure(step);
  const [copied, setCopied] = useState(false);
  if (!f) return null;
  return (
    <div className="space-y-2 rounded-md border border-destructive/30 bg-destructive/10 px-2.5 py-2">
      <div className="flex flex-wrap items-center gap-1.5 text-[11.5px] text-destructive">
        <span className="font-medium">{SOURCE[f.source]}</span>
        {f.code && <span className="rounded border border-destructive/40 px-1.5 font-mono text-[11px]">{f.code}</span>}
        {f.upstreamStatus && <span className="rounded border border-destructive/40 px-1.5 font-mono text-[11px]">HTTP {f.upstreamStatus}</span>}
      </div>
      <p className="whitespace-pre-wrap break-words text-[13px] text-destructive">{f.message}</p>
      {f.fix && (
        <div className="rounded border border-border bg-background/60 px-2 py-1.5 text-[12.5px]">
          <span className="mb-0.5 flex items-center gap-1 text-[11px] text-muted-foreground"><Wrench className="h-3 w-3" /> Suggested fix</span>
          {f.fix}
        </div>
      )}
      {f.raw && (
        <button type="button" onClick={() => void navigator.clipboard?.writeText(f.raw).then(() => { setCopied(true); setTimeout(() => setCopied(false), 1400); })} className="inline-flex items-center gap-1 text-[11px] text-muted-foreground hover:text-foreground">
          {copied ? <Check className="h-3 w-3" /> : <Copy className="h-3 w-3" />} {copied ? "Copied" : "Copy the raw error"}
        </button>
      )}
    </div>
  );
}

/** The failed steps under an agent, a delegation or a turn, each with its reason, a click away. */
export function FailedSteps({ step, trace, onOpen }: { step: Step; trace: Trace; onOpen?: (id: string) => void }) {
  const failed = failedUnder(step);
  if (!failed.length) return null;
  return (
    <ul className="space-y-1.5">
      {failed.map((f) => {
        const why = explainFailure(f);
        return (
          <li key={f.id}>
            <button type="button" onClick={() => onOpen?.(f.id)} className="w-full rounded-md border border-destructive/30 bg-destructive/[0.06] px-2.5 py-1.5 text-left hover:bg-destructive/10">
              <span className="flex items-baseline justify-between gap-2 text-[12px]">
                <span className="truncate font-medium text-destructive">{f.label}{f.kind === "model" && <span className="font-normal text-muted-foreground"> {f.detail}</span>}</span>
                <span className="flex-none font-mono text-[10.5px] text-muted-foreground">{agentOfStep(trace, f)} · +{dur(f.start)}</span>
              </span>
              {why && <span className="mt-0.5 block max-h-8 overflow-hidden text-[11.5px] text-muted-foreground">{why.code ? `${why.code}: ` : ""}{why.message}</span>}
            </button>
          </li>
        );
      })}
    </ul>
  );
}
