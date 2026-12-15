import { useState } from "react";
import { Archive, CheckCircle2, Eye, GitPullRequest, RotateCcw, ShieldCheck, TriangleAlert } from "lucide-react";
import { cn } from "@/lib/utils";
import { useSetFailureState, type FailureCause, type FailureEvent } from "@/lib/api/traces";
import { ago, when } from "@/lib/traces/when";

type Look = { label: string; className: string; icon?: typeof CheckCircle2 };

function lookOf(c: FailureCause): Look {
  switch (c.status) {
    case "regressed":
      return { label: "Regressed", className: "border-destructive/50 bg-destructive/10 text-destructive", icon: TriangleAlert };
    case "resolved":
      return c.verified
        ? { label: "Fix verified", className: "border-emerald-500/40 bg-emerald-500/10 text-emerald-500", icon: ShieldCheck }
        : { label: "Watching the fix", className: "border-sky-500/40 bg-sky-500/10 text-sky-400", icon: Eye };
    case "archived":
      return { label: "Archived", className: "border-border bg-muted text-muted-foreground" };
    default:
      return { label: "Open", className: "border-border text-muted-foreground" };
  }
}

const perDay = (n?: number) => (n === undefined ? "—" : n >= 10 ? Math.round(n).toString() : n.toFixed(1).replace(/\.0$/, ""));

function isLink(ref: string) {
  return /^https?:\/\//i.test(ref);
}

export function FixRef({ fix }: { fix?: string }) {
  if (!fix) return null;
  const label = fix.replace(/^https?:\/\/(www\.)?github\.com\//i, "").replace(/\/pull\//, "#");
  return isLink(fix) ? (
    <a href={fix} target="_blank" rel="noreferrer" onClick={(e) => e.stopPropagation()} className="inline-flex items-center gap-1 text-primary hover:underline">
      <GitPullRequest className="h-3 w-3" />{label}
    </a>
  ) : (
    <span className="inline-flex items-center gap-1"><GitPullRequest className="h-3 w-3" />{fix}</span>
  );
}

/** The status of a cause, as a small badge: open, regressed (with the failures since the fix), a fix being watched, a verified fix, or archived. */
export function FailureStatusBadge({ cause }: { cause: FailureCause }) {
  const look = lookOf(cause);
  const title =
    cause.status === "regressed"
      ? `Resolved ${cause.status_ns ? when(cause.status_ns) : ""}, failed ${cause.since_status} more times since`
      : cause.status === "resolved" && cause.verified
        ? `No failure since the fix of ${cause.status_ns ? when(cause.status_ns) : ""}`
        : cause.status === "resolved"
          ? `Resolved ${cause.status_ns ? when(cause.status_ns) : ""}: no failure since, waiting to confirm it holds`
          : cause.status_ns
            ? `${look.label} by ${cause.status_by} on ${when(cause.status_ns)}`
            : undefined;
  const Icon = look.icon;
  return (
    <span title={title} className={cn("inline-flex items-center gap-1 whitespace-nowrap rounded border px-1.5 text-[11px]", look.className)}>
      {Icon && <Icon className="h-3 w-3" />}
      {look.label}
      {cause.status === "regressed" && !!cause.since_status && <span className="font-mono">+{cause.since_status}</span>}
    </span>
  );
}

const EVENT: Record<FailureEvent["status"], string> = { resolved: "Resolved", archived: "Archived", open: "Reopened" };

function History({ events }: { events: FailureEvent[] }) {
  return (
    <ol className="relative ml-1 space-y-2 border-l border-border pl-4">
      {events.map((e, i) => (
        <li key={i} className="relative text-xs">
          <span className={cn("absolute -left-[21px] top-1 h-2 w-2 rounded-full", e.status === "resolved" ? "bg-emerald-500" : e.status === "archived" ? "bg-muted-foreground" : "bg-amber-400")} />
          <span className="font-medium">{EVENT[e.status]}</span> by {e.changed_by} · <span title={when(e.changed_ns)}>{ago(e.changed_ns)}</span>
          {e.note && <span className="text-muted-foreground"> · {e.note}</span>}
          {e.fix && <span className="ml-1.5"><FixRef fix={e.fix} /></span>}
        </li>
      ))}
    </ol>
  );
}

function Effect({ cause }: { cause: FailureCause }) {
  if (cause.status !== "resolved" && cause.status !== "regressed") return null;
  const failedAgain = cause.status === "regressed";
  return (
    <div className="grid grid-cols-2 gap-4 sm:grid-cols-4">
      <div>
        <div className="font-mono text-[10px] uppercase tracking-wider text-muted-foreground">Before the fix</div>
        <div className="text-base font-semibold tabular-nums">{perDay(cause.rate_before)}<span className="ml-1 text-xs font-normal text-muted-foreground">a day</span></div>
      </div>
      <div>
        <div className="font-mono text-[10px] uppercase tracking-wider text-muted-foreground">Since the fix</div>
        <div className={cn("text-base font-semibold tabular-nums", failedAgain ? "text-destructive" : "text-emerald-500")}>{perDay(cause.rate_after ?? 0)}<span className="ml-1 text-xs font-normal text-muted-foreground">a day · {cause.since_status ?? 0} in all</span></div>
      </div>
      <div>
        <div className="font-mono text-[10px] uppercase tracking-wider text-muted-foreground">Failures avoided</div>
        <div className="text-base font-semibold tabular-nums">{failedAgain ? "—" : (cause.avoided ?? 0).toLocaleString()}</div>
      </div>
      <div>
        <div className="font-mono text-[10px] uppercase tracking-wider text-muted-foreground">Verdict</div>
        <div className={cn("text-sm font-medium", failedAgain ? "text-destructive" : cause.verified ? "text-emerald-500" : "text-sky-400")}>
          {failedAgain ? "The fix did not hold" : cause.verified ? "The fix holds" : "Too early to tell"}
        </div>
        {!failedAgain && !cause.verified && cause.status_ns && <div className="text-[11px] text-muted-foreground">fixed {ago(cause.status_ns)}</div>}
      </div>
    </div>
  );
}

/** What the team decided about this cause and the fix it linked, whether the fix holds, its history, and the buttons to resolve it, archive it, or open it again. */
export function FailureStateBar({ cause }: { cause: FailureCause }) {
  const set = useSetFailureState();
  const [note, setNote] = useState("");
  const [fix, setFix] = useState("");
  const key = { kind: cause.kind, step: cause.step, code: cause.code, message: cause.message };
  const decided = cause.status !== "open";
  const history = cause.history ?? [];
  return (
    <div className="space-y-3 border-b border-border/60 bg-muted/20 px-4 py-3 text-xs">
      <div className="flex flex-wrap items-center gap-2">
        <FailureStatusBadge cause={cause} />
        {decided && cause.status_ns ? (
          <span className="text-muted-foreground">
            {cause.status === "regressed" ? "Resolved" : cause.status === "archived" ? "Archived" : "Resolved"} by <span className="text-foreground">{cause.status_by}</span> on {when(cause.status_ns)}
            {cause.status_note && <> · <span className="text-foreground">{cause.status_note}</span></>}
            {cause.status_fix && <> · <FixRef fix={cause.status_fix} /></>}
            {cause.status === "regressed" && <> · failed <span className="font-medium text-destructive">{cause.since_status}</span> more times since</>}
          </span>
        ) : (
          <span className="text-muted-foreground">Nobody has handled this cause yet.</span>
        )}
        <span className="ml-auto flex flex-wrap items-center gap-2">
          {cause.status !== "resolved" && (
            <>
              <input aria-label="Resolution note" value={note} maxLength={500} onChange={(e) => setNote(e.target.value)} onClick={(e) => e.stopPropagation()} placeholder="What fixed it" className="h-7 w-48 rounded-md border border-border bg-background px-2 text-xs" />
              <input aria-label="Fix link" value={fix} maxLength={300} onChange={(e) => setFix(e.target.value)} onClick={(e) => e.stopPropagation()} placeholder="Pull request or commit link" className="h-7 w-56 rounded-md border border-border bg-background px-2 text-xs" />
              <button type="button" disabled={set.isPending} onClick={() => set.mutate({ ...key, status: "resolved", note, fix }, { onSuccess: () => { setNote(""); setFix(""); } })} className="inline-flex h-7 items-center gap-1 rounded-md border border-emerald-500/40 px-2 text-emerald-500 hover:bg-emerald-500/10 disabled:opacity-50">
                <CheckCircle2 className="h-3.5 w-3.5" /> Mark resolved
              </button>
            </>
          )}
          {cause.status !== "archived" && (
            <button type="button" disabled={set.isPending} onClick={() => set.mutate({ ...key, status: "archived" })} className="inline-flex h-7 items-center gap-1 rounded-md border border-border px-2 hover:bg-muted disabled:opacity-50">
              <Archive className="h-3.5 w-3.5" /> Archive
            </button>
          )}
          {decided && (
            <button type="button" disabled={set.isPending} onClick={() => set.mutate({ ...key, status: "open" })} className="inline-flex h-7 items-center gap-1 rounded-md border border-border px-2 hover:bg-muted disabled:opacity-50">
              <RotateCcw className="h-3.5 w-3.5" /> Reopen
            </button>
          )}
        </span>
      </div>
      <Effect cause={cause} />
      {history.length > 0 && (
        <div>
          <div className="mb-1.5 font-mono text-[10px] uppercase tracking-wider text-muted-foreground">History</div>
          <History events={history} />
        </div>
      )}
      {set.error && <span role="alert" className="block text-destructive">Could not save the status: {set.error instanceof Error ? set.error.message : "the gateway did not answer"}.</span>}
    </div>
  );
}
