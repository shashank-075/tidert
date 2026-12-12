/**
 * Unified audit timeline.
 *
 * Backed by GET /admin/audit/timeline which merges every audit-tracked
 * surface the gateway owns (plan changes, model edits, provider edits)
 * into one chronological feed.
 *
 * Filters are client-side toggles that re-run the query with a
 * narrower ``kinds=`` allowlist — keeps the SQL footprint small.
 */
import { useState } from "react";
import {
  History,
  Boxes,
  Layers,
  Server,
  ChevronDown,
  ChevronUp,
} from "lucide-react";
import { Link } from "react-router-dom";
import { PageContainer, SectionHeader } from "@/components/admin/Primitives";
import { ExportButton } from "@/components/admin/ExportButton";
import { Badge } from "@/components/ui/badge";
import { Input } from "@/components/ui/input";
import { Button } from "@/components/ui/button";
import {
  Select, SelectContent, SelectItem, SelectTrigger, SelectValue,
} from "@/components/ui/select";
import { UserCell } from "@/components/admin/UserCell";
import { useAuditTimeline, type AuditEvent } from "@/lib/api/usage";

const KINDS = [
  { id: "plan_change", label: "Plans", icon: Layers },
  { id: "model_modified", label: "Models", icon: Boxes },
  { id: "provider_modified", label: "Providers", icon: Server },
];

export default function Audit() {
  const [days, setDays] = useState<number>(30);
  const [limit, setLimit] = useState<number>(200);
  const [activeKinds, setActiveKinds] = useState<string[]>([]);
  const [userFilter, setUserFilter] = useState<string>("");
  const [expanded, setExpanded] = useState<Set<number>>(new Set());

  const q = useAuditTimeline({
    days,
    limit,
    userId: userFilter.trim() || undefined,
    kinds: activeKinds.length > 0 ? activeKinds : undefined,
  });

  const toggleKind = (id: string) => {
    setActiveKinds((prev) =>
      prev.includes(id) ? prev.filter((k) => k !== id) : [...prev, id],
    );
  };

  return (
    <PageContainer>
      <SectionHeader
        title="Audit timeline"
        description="Plan, model and provider changes."
        action={
          q.data && (
            <ExportButton
              rows={q.data.events}
              filename={`audit-${days}d`}
              columns={[
                { key: "ts", label: "timestamp" },
                { key: "kind", label: "kind" },
                { key: "subkind", label: "subkind" },
                { key: "actor_id", label: "actor_id" },
                { key: "user_id", label: "user_id" },
                { key: "summary", label: "summary" },
                {
                  key: "details",
                  label: "details_json",
                  format: (v) => JSON.stringify(v),
                },
              ]}
            />
          )
        }
      />

      <div className="surface mt-4 flex flex-wrap items-center gap-2 rounded-lg p-3">
        <div className="flex items-center gap-1">
          {KINDS.map(({ id, label, icon: Icon }) => {
            const on = activeKinds.includes(id);
            return (
              <button
                key={id}
                type="button"
                onClick={() => toggleKind(id)}
                aria-pressed={on}
                className={`flex items-center gap-1 rounded border px-2.5 py-1 font-mono text-[10px] uppercase tracking-wider transition ${
                  on
                    ? "border-primary bg-primary/10 text-primary"
                    : "border-border text-muted-foreground hover:bg-secondary/40"
                }`}
                title={`Filter: ${label}`}
              >
                <Icon className="h-3 w-3" />
                {label}
              </button>
            );
          })}
          {activeKinds.length > 0 && (
            <button
              type="button"
              onClick={() => setActiveKinds([])}
              className="ml-1 font-mono text-[10px] uppercase tracking-wider text-muted-foreground hover:text-foreground"
            >
              clear
            </button>
          )}
        </div>

        <span className="ml-2 font-mono text-[10px] uppercase tracking-wider text-muted-foreground">
          window
        </span>
        <Select value={String(days)} onValueChange={(v) => setDays(Number(v))}>
          <SelectTrigger className="w-32 font-mono text-xs">
            <SelectValue />
          </SelectTrigger>
          <SelectContent>
            <SelectItem value="7">last 7 days</SelectItem>
            <SelectItem value="14">last 14 days</SelectItem>
            <SelectItem value="30">last 30 days</SelectItem>
            <SelectItem value="90">last 90 days</SelectItem>
            <SelectItem value="180">last 180 days</SelectItem>
            <SelectItem value="365">last 365 days</SelectItem>
          </SelectContent>
        </Select>

        <span className="ml-2 font-mono text-[10px] uppercase tracking-wider text-muted-foreground">
          limit
        </span>
        <Select value={String(limit)} onValueChange={(v) => setLimit(Number(v))}>
          <SelectTrigger className="w-24 font-mono text-xs">
            <SelectValue />
          </SelectTrigger>
          <SelectContent>
            <SelectItem value="50">50</SelectItem>
            <SelectItem value="100">100</SelectItem>
            <SelectItem value="200">200</SelectItem>
            <SelectItem value="500">500</SelectItem>
            <SelectItem value="1000">1000</SelectItem>
          </SelectContent>
        </Select>

        <Input
          value={userFilter}
          onChange={(e) => setUserFilter(e.target.value)}
          placeholder="user_id (plan changes only)"
          className="ml-2 w-64 font-mono text-xs"
        />
      </div>

      {q.isLoading && !q.data ? (
        <div className="surface mt-4 rounded-lg p-12 text-center font-mono text-xs text-muted-foreground">
          loading audit feed…
        </div>
      ) : q.error ? (
        <div className="surface mt-4 rounded-lg p-6 text-sm text-destructive">
          {(q.error as Error).message}
        </div>
      ) : !q.data || q.data.events.length === 0 ? (
        <div className="surface mt-4 rounded-lg p-12 text-center font-mono text-xs text-muted-foreground">
          No audit events in the last {days} day{days === 1 ? "" : "s"}
          {userFilter ? ` for user ${userFilter.slice(0, 12)}…` : ""}.
        </div>
      ) : (
        <ol className="mt-4 space-y-2">
          {q.data.events.map((evt, i) => {
            const isOpen = expanded.has(i);
            return (
              <li key={`${evt.ts}-${i}`}>
                <Row
                  evt={evt}
                  open={isOpen}
                  onToggle={() => {
                    setExpanded((prev) => {
                      const next = new Set(prev);
                      if (next.has(i)) next.delete(i);
                      else next.add(i);
                      return next;
                    });
                  }}
                />
              </li>
            );
          })}
        </ol>
      )}

      {q.data && (
        <div className="mt-4 text-center font-mono text-[10px] text-muted-foreground">
          {q.data.events.length} event{q.data.events.length === 1 ? "" : "s"} ·
          sources: {Object.keys(q.data.sources).join(" + ")}
        </div>
      )}
    </PageContainer>
  );
}

function Row({
  evt,
  open,
  onToggle,
}: {
  evt: AuditEvent;
  open: boolean;
  onToggle: () => void;
}) {
  const Icon = KIND_ICON[evt.kind] ?? History;
  const subColor = SUBKIND_COLOR[evt.subkind ?? ""] ?? "secondary";
  const ts = evt.ts ? new Date(evt.ts) : null;

  return (
    <div className="surface rounded-lg">
      <button
        type="button"
        onClick={onToggle}
        aria-expanded={open}
        aria-label="Toggle audit event details"
        className="flex w-full items-center gap-3 px-4 py-3 text-left hover:bg-secondary/30"
      >
        <Icon className="h-4 w-4 shrink-0 text-muted-foreground" />
        <div className="min-w-0 flex-1">
          <div className="flex items-center gap-2">
            <Badge
              variant="outline"
              className="font-mono text-[9px] uppercase"
            >
              {evt.kind.replace("_", " ")}
            </Badge>
            {evt.subkind && (
              <Badge
                variant={subColor as "secondary" | "default" | "destructive" | "outline"}
                className="font-mono text-[9px]"
              >
                {evt.subkind}
              </Badge>
            )}
            <span className="truncate text-sm">{evt.summary}</span>
          </div>
          <div className="mt-1 flex flex-wrap items-center gap-3 font-mono text-[10px] text-muted-foreground">
            <span>{ts ? ts.toLocaleString() : "—"}</span>
            {evt.user_id && (
              <span className="flex items-center gap-1">
                user:
                <UserCell user_id={evt.user_id} variant="compact" />
              </span>
            )}
            {evt.actor_id && (
              <span className="flex items-center gap-1">
                by:
                <UserCell user_id={evt.actor_id} variant="compact" />
              </span>
            )}
          </div>
        </div>
        {Object.keys(evt.details || {}).length > 0 &&
          (open ? (
            <ChevronUp className="h-4 w-4 text-muted-foreground" />
          ) : (
            <ChevronDown className="h-4 w-4 text-muted-foreground" />
          ))}
      </button>
      {open && Object.keys(evt.details || {}).length > 0 && (
        <div className="border-t border-border px-4 py-3">
          <DetailsPanel kind={evt.kind} details={evt.details} />
        </div>
      )}
    </div>
  );
}

function DetailsPanel({
  kind,
  details,
}: {
  kind: string;
  details: Record<string, unknown>;
}) {
  if (kind === "plan_change") {
    return (
      <div className="space-y-1 font-mono text-xs">
        <KV
          k="from"
          v={
            details.from_plan_id ? (
              <Link
                to={`/plans`}
                className="text-primary hover:underline"
              >
                {String(details.from_plan_id)}
              </Link>
            ) : (
              "—"
            )
          }
        />
        <KV
          k="to"
          v={
            details.to_plan_id ? (
              <Link
                to={`/plans`}
                className="text-primary hover:underline"
              >
                {String(details.to_plan_id)}
              </Link>
            ) : (
              "—"
            )
          }
        />
        {details.reason ? <KV k="reason" v={String(details.reason)} /> : null}
      </div>
    );
  }
  if (kind === "model_modified") {
    return (
      <div className="space-y-1 font-mono text-xs">
        <KV
          k="alias"
          v={
            <Link
              to={`/models`}
              className="text-primary hover:underline"
            >
              {String(details.alias)}
            </Link>
          }
        />
        <KV k="provider" v={String(details.provider_slug ?? "—")} />
        <KV k="real_model_id" v={String(details.real_model_id ?? "—")} />
      </div>
    );
  }
  if (kind === "provider_modified") {
    return (
      <div className="space-y-1 font-mono text-xs">
        <KV
          k="slug"
          v={
            <Link
              to={`/providers`}
              className="text-primary hover:underline"
            >
              {String(details.slug)}
            </Link>
          }
        />
        {details.name ? <KV k="name" v={String(details.name)} /> : null}
      </div>
    );
  }
  return (
    <pre className="overflow-auto font-mono text-[10px] text-muted-foreground">
      {JSON.stringify(details, null, 2)}
    </pre>
  );
}

function KV({ k, v }: { k: string; v: React.ReactNode }) {
  return (
    <div className="grid grid-cols-[100px_1fr] gap-2">
      <span className="text-muted-foreground">{k}</span>
      <span>{v}</span>
    </div>
  );
}

const KIND_ICON: Record<string, React.ComponentType<{ className?: string }>> = {
  plan_change: Layers,
  model_modified: Boxes,
  provider_modified: Server,
};

const SUBKIND_COLOR: Record<string, string> = {
  upgrade: "default",
  downgrade: "destructive",
  initial: "secondary",
  admin: "outline",
  created: "default",
  updated: "secondary",
  cancel: "destructive",
  reactivate: "default",
};
