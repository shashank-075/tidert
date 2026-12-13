import { cn } from "@/lib/utils";
import { SEVERITY_TONE, agentOfStep, reportsUnder, type ProblemReport } from "@/lib/traces/failures";
import { dur } from "@/lib/traces/format";
import type { Step, Trace } from "@/lib/traces/tree";

export function SeverityBadge({ severity }: { severity: string }) {
  return <span className={cn("rounded border px-1.5 font-mono text-[10.5px] uppercase tracking-wide", SEVERITY_TONE[severity] ?? "border-border text-muted-foreground")}>{severity || "unrated"}</span>;
}

/** A problem the agent reported itself: what it was doing, what stopped it and what would unblock it. */
export function ProblemReportDetails({ report }: { report: ProblemReport }) {
  const rows: [string, string][] = [
    ["Trying to", report.tried],
    ["Blocked by", report.blocker],
    ["Needs", report.needs],
    ["Tool involved", report.tool],
  ];
  return (
    <div className="space-y-1.5">
      <div className="flex items-start gap-2">
        <SeverityBadge severity={report.severity} />
        <span className="text-[13px] font-medium leading-snug">{report.summary}</span>
      </div>
      <dl className="grid grid-cols-[auto_1fr] gap-x-3 gap-y-1 text-[12px]">
        {rows.filter(([, v]) => v).map(([k, v]) => (
          <div key={k} className="contents">
            <dt className="text-muted-foreground">{k}</dt>
            <dd className={cn("whitespace-pre-wrap break-words", k === "Tool involved" && "font-mono text-[11.5px]")}>{v}</dd>
          </div>
        ))}
      </dl>
    </div>
  );
}

/** The problems reported anywhere under a step, each opening the call that carries it. */
export function ReportedProblems({ step, trace, onOpen }: { step: Step; trace: Trace; onOpen?: (id: string) => void }) {
  const reports = reportsUnder(step);
  if (!reports.length) return null;
  return (
    <ul className="space-y-1.5">
      {reports.map(({ step: r, report }) => (
        <li key={r.id}>
          <button type="button" onClick={() => onOpen?.(r.id)} className="w-full rounded-md border border-amber-500/30 bg-amber-500/[0.06] px-2.5 py-1.5 text-left hover:bg-amber-500/10">
            <span className="flex items-baseline justify-between gap-2 text-[12px]">
              <span className="flex min-w-0 items-baseline gap-1.5"><SeverityBadge severity={report.severity} /><span className="truncate font-medium">{report.summary}</span></span>
              <span className="flex-none font-mono text-[10.5px] text-muted-foreground">{agentOfStep(trace, r)} · +{dur(r.start)}</span>
            </span>
            {report.blocker && <span className="mt-0.5 block max-h-8 overflow-hidden text-[11.5px] text-muted-foreground">{report.blocker}</span>}
          </button>
        </li>
      ))}
    </ul>
  );
}
