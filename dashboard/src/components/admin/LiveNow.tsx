import { Link } from "react-router-dom";
import { useUserDirectory } from "@/lib/api/auth";
import { useCredentials } from "@/lib/api/config";
import { useLiveDispatch } from "@/lib/api/live";
import { useLiveSessions, useUsageLive } from "@/lib/api/usage";
import { cn } from "@/lib/utils";
import { ago, useNow } from "@/lib/now";
import { usd } from "@/lib/spend";

function Tile({ label, value, hint, tone }: { label: string; value: string; hint?: string; tone?: "live" | "bad" }) {
  return (
    <div className="rounded-md border border-border/40 bg-background/40 px-3 py-2.5">
      <div className="font-mono text-[10px] uppercase tracking-wider text-muted-foreground">{label}</div>
      <div className={cn("mt-1 font-mono text-lg font-semibold tabular-nums", tone === "live" && "text-primary", tone === "bad" && "text-destructive")}>{value}</div>
      {hint && <div className="font-mono text-[10px] text-muted-foreground">{hint}</div>}
    </div>
  );
}

export function LiveStatus() {
  const live = useUsageLive(60);
  const dispatch = useLiveDispatch();
  const now = useNow();
  const fresh = live.dataUpdatedAt ? Math.round((now - live.dataUpdatedAt) / 1000) : null;
  return (
    <span className="flex items-center gap-2 font-mono text-[11px] text-muted-foreground">
      <span className="relative flex h-2 w-2">
        <span className={cn("absolute inset-0 rounded-full opacity-60", dispatch.connected && "animate-ping", dispatch.connected ? "bg-primary" : "bg-muted-foreground")} />
        <span className={cn("relative inline-flex h-2 w-2 rounded-full", dispatch.connected ? "bg-primary" : "bg-muted-foreground")} />
      </span>
      {dispatch.connected ? "live" : "reconnecting"}
      {fresh !== null && <span>· updated {fresh} s ago</span>}
    </span>
  );
}

export function LiveNow() {
  const live = useUsageLive(60);
  const sessions = useLiveSessions(300, 20);
  const dispatch = useLiveDispatch();
  const dir = useUserDirectory();
  const now = useNow();
  const d = live.data;
  const who = (id: string) => {
    const u = dir.data?.get(id);
    return u?.email || u?.display_name || (id ? `${id.slice(0, 12)}…` : "unknown user");
  };
  const rows = sessions.data?.sessions ?? [];

  return (
    <div className="space-y-4">
      <div className="grid grid-cols-2 gap-3 sm:grid-cols-3 lg:grid-cols-6">
        <Tile label="In flight" value={dispatch.data ? String(dispatch.data.inflight) : "—"} hint="calls on the wire now" tone={dispatch.data && dispatch.data.inflight > 0 ? "live" : undefined} />
        <Tile label="Calls / min" value={d ? String(d.requests) : "—"} hint="last 60 s" />
        <Tile label="Conversations" value={sessions.data ? String(sessions.data.total) : "—"} hint="active, last 5 min" />
        <Tile label="Spend" value={d ? usd(d.cost_usd) : "—"} hint="last 60 s" />
        <Tile label="Latency p50" value={d?.p50_latency_ms != null ? `${(d.p50_latency_ms / 1000).toFixed(1)} s` : "—"} hint={d?.p95_latency_ms != null ? `p95 ${(d.p95_latency_ms / 1000).toFixed(1)} s` : "last 60 s"} />
        <Tile label="Errors" value={d ? String(d.errors) : "—"} hint="last 60 s" tone={d && d.errors > 0 ? "bad" : undefined} />
      </div>

      <div>
        <div className="mb-2 flex items-baseline justify-between">
          <div className="text-sm font-medium">Working now</div>
          <div className="font-mono text-[11px] text-muted-foreground">conversations with a model call in the last 5 minutes</div>
        </div>
        {sessions.isLoading && !sessions.data ? (
          <p className="py-6 text-center font-mono text-xs text-muted-foreground">Loading…</p>
        ) : rows.length === 0 ? (
          <p className="rounded-md border border-dashed border-border py-6 text-center text-sm text-muted-foreground">
            Nobody is working right now.{d?.last_event_at ? ` The last call was ${ago(now, d.last_event_at)}.` : ""}
          </p>
        ) : (
          <ul className="divide-y divide-border rounded-md border border-border">
            {rows.map((s) => {
              const quiet = now - new Date(s.last_call_at).getTime() > 30_000;
              return (
                <li key={s.session_id}>
                  <Link to={`/sessions/${encodeURIComponent(s.session_id)}`} className="grid grid-cols-[auto_1fr_auto] items-center gap-3 px-3 py-2.5 hover:bg-muted/40 md:grid-cols-[auto_minmax(0,2fr)_minmax(0,1.5fr)_repeat(4,auto)]">
                    <span className="relative flex h-2 w-2">
                      {!quiet && <span className="absolute inset-0 animate-ping rounded-full bg-primary opacity-60" />}
                      <span className={cn("relative inline-flex h-2 w-2 rounded-full", quiet ? "bg-muted-foreground/50" : "bg-primary")} />
                    </span>
                    <span className="min-w-0">
                      <span className="block truncate text-sm">{who(s.user_id)}</span>
                      <span className="block truncate font-mono text-[11px] text-muted-foreground md:hidden">{s.app_id || "—"} · {ago(now, s.last_call_at)}</span>
                    </span>
                    <span className="hidden min-w-0 truncate font-mono text-xs text-muted-foreground md:block">{s.app_id || "—"} · {s.model || "—"}</span>
                    <span className="hidden font-mono text-xs tabular-nums text-muted-foreground md:block">{s.agents > 1 ? `${s.agents} agents` : "1 agent"}</span>
                    <span className="hidden font-mono text-xs tabular-nums text-muted-foreground md:block">{s.calls} calls{s.errors > 0 && <span className="text-destructive"> · {s.errors} errors</span>}</span>
                    <span className="font-mono text-sm tabular-nums">{usd(s.cost_usd)}</span>
                    <span className="hidden w-20 text-right font-mono text-[11px] text-muted-foreground md:block">{ago(now, s.last_call_at)}</span>
                  </Link>
                </li>
              );
            })}
          </ul>
        )}
      </div>
    </div>
  );
}

export function ProviderKeys() {
  const dispatch = useLiveDispatch();
  const creds = useCredentials();
  const names = new Map((creds.data?.rows ?? []).map((c) => [c.id, `${c.provider_slug} · ${c.label}`]));
  const rows = dispatch.data?.rows ?? [];
  return (
    <div>
      <div className="mb-2 flex items-baseline justify-between">
        <div className="text-sm font-medium">Provider keys</div>
        <div className="font-mono text-[11px] text-muted-foreground">pushed live by the gateway</div>
      </div>
      {!dispatch.data ? (
        <p className="py-4 text-center font-mono text-xs text-muted-foreground">{dispatch.error ?? "Connecting…"}</p>
      ) : rows.length === 0 ? (
        <p className="py-4 text-center text-sm text-muted-foreground">No provider key has been used since the gateway started.</p>
      ) : (
        <ul className="divide-y divide-border rounded-md border border-border">
          {rows.map((r) => (
            <li key={r.cred_id} className="grid grid-cols-[1fr_auto] items-center gap-3 px-3 py-2.5 md:grid-cols-[minmax(0,1fr)_repeat(4,auto)]">
              <span className="truncate text-sm">{names.get(r.cred_id) ?? `${r.cred_id.slice(0, 8)}…`}</span>
              <span className="hidden font-mono text-xs tabular-nums text-muted-foreground md:block">{r.inflight} in flight</span>
              <span className="hidden font-mono text-xs tabular-nums text-muted-foreground md:block">{r.total_dispatched.toLocaleString()} sent</span>
              <span className={cn("hidden font-mono text-xs tabular-nums md:block", r.consecutive_429s > 0 ? "text-warning" : "text-muted-foreground")}>{r.consecutive_429s} rate limits in a row</span>
              <span className={cn("rounded-full px-2 py-0.5 font-mono text-[10px]", r.blocked ? "bg-destructive/15 text-destructive" : "bg-success/15 text-success")}>
                {r.blocked ? `blocked ${r.blocked_for_s} s` : "ok"}
              </span>
            </li>
          ))}
        </ul>
      )}
    </div>
  );
}
