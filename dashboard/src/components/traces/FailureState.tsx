import { useState } from "react";
import { Archive, CheckCircle2, RotateCcw, TriangleAlert } from "lucide-react";
import { cn } from "@/lib/utils";
import { useSetFailureState, type FailureCause, type FailureStatus } from "@/lib/api/traces";
import { when } from "@/lib/traces/when";

const LOOK: Record<FailureStatus, { label: string; className: string }> = {
  open: { label: "Open", className: "border-border text-muted-foreground" },
  regressed: { label: "Regressed", className: "border-destructive/50 bg-destructive/10 text-destructive" },
  resolved: { label: "Resolved", className: "border-emerald-500/40 bg-emerald-500/10 text-emerald-500" },
  archived: { label: "Archived", className: "border-border bg-muted text-muted-foreground" },
};

/** The status of a cause, as a small badge; a regressed cause says how often it failed since it was resolved. */
export function FailureStatusBadge({ cause }: { cause: FailureCause }) {
  const look = LOOK[cause.status] ?? LOOK.open;
  const title =
    cause.status === "regressed"
      ? `Resolved ${cause.status_ns ? when(cause.status_ns) : ""}, failed ${cause.since_status} more times since`
      : cause.status_ns
        ? `${look.label} by ${cause.status_by} on ${when(cause.status_ns)}`
        : undefined;
  return (
    <span title={title} className={cn("inline-flex items-center gap-1 whitespace-nowrap rounded border px-1.5 text-[11px]", look.className)}>
      {cause.status === "regressed" && <TriangleAlert className="h-3 w-3" />}
      {look.label}
      {cause.status === "regressed" && !!cause.since_status && <span className="font-mono">+{cause.since_status}</span>}
    </span>
  );
}

/** Who decided what about this cause, and the buttons to resolve it with a note, archive it, or open it again. */
export function FailureStateBar({ cause }: { cause: FailureCause }) {
  const set = useSetFailureState();
  const [note, setNote] = useState("");
  const key = { kind: cause.kind, step: cause.step, code: cause.code, message: cause.message };
  const decided = cause.status !== "open";
  return (
    <div className="flex flex-wrap items-center gap-2 border-b border-border/60 bg-muted/20 px-4 py-2 text-xs">
      <FailureStatusBadge cause={cause} />
      {decided && cause.status_ns ? (
        <span className="text-muted-foreground">
          {cause.status === "regressed" ? "Resolved" : LOOK[cause.status].label} by <span className="text-foreground">{cause.status_by}</span> on {when(cause.status_ns)}
          {cause.status_note && <> · <span className="text-foreground">{cause.status_note}</span></>}
          {cause.status === "regressed" && <> · failed <span className="font-medium text-destructive">{cause.since_status}</span> more times since</>}
        </span>
      ) : (
        <span className="text-muted-foreground">Nobody has handled this cause yet.</span>
      )}
      <span className="ml-auto flex items-center gap-2">
        {cause.status !== "resolved" && (
          <>
            <input
              aria-label="Resolution note"
              value={note}
              maxLength={500}
              onChange={(e) => setNote(e.target.value)}
              placeholder="What fixed it (optional)"
              className="h-7 w-56 rounded-md border border-border bg-background px-2 text-xs"
            />
            <button type="button" disabled={set.isPending} onClick={() => set.mutate({ ...key, status: "resolved", note }, { onSuccess: () => setNote("") })} className="inline-flex h-7 items-center gap-1 rounded-md border border-emerald-500/40 px-2 text-emerald-500 hover:bg-emerald-500/10 disabled:opacity-50">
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
      {set.error && <span role="alert" className="basis-full text-destructive">Could not save the status: {set.error instanceof Error ? set.error.message : "the gateway did not answer"}.</span>}
    </div>
  );
}
