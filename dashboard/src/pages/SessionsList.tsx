import { useEffect, useState } from "react";
import { Link, useSearchParams } from "react-router-dom";
import { MessagesSquare, AlertTriangle, Database, Network, Search, X, Users } from "lucide-react";
import { PageContainer, SectionHeader } from "@/components/admin/Primitives";
import { UserCell } from "@/components/admin/UserCell";
import { ExportButton } from "@/components/admin/ExportButton";
import { Badge } from "@/components/ui/badge";
import { Input } from "@/components/ui/input";
import { Button } from "@/components/ui/button";
import { TableScroll } from "@/components/ui/table-scroll";
import {
  Select, SelectContent, SelectItem, SelectTrigger, SelectValue,
} from "@/components/ui/select";
import { useSessionsPage, useUsageByApp } from "@/lib/api/usage";
import { SearchPicker } from "@/components/admin/SearchPicker";
import { PERIODS } from "@/components/admin/PeriodPicker";
import { Pager } from "@/components/admin/Pager";
import { SortHeader } from "@/components/admin/SortHeader";
import { useSort } from "@/lib/sort";
import { usd } from "@/lib/traces/format";
import { cn } from "@/lib/utils";
import { useUserDirectory } from "@/lib/api/auth";

/**
 * Recent sessions index. Click a session -> SessionDetail timeline.
 * Optional ?user_id=X or ?app_id=Y query filters.
 */
const PAGE = 50;

export default function SessionsList() {
  const [days, setDays] = useState<number>(7);
  const [search] = useSearchParams();
  const initialUserId = search.get("user_id") || "";
  const initialAppId = search.get("app_id") || "";
  const [userIdFilter, setUserIdFilter] = useState<string>(initialUserId);
  const [appIdFilter, setAppIdFilter] = useState<string>(initialAppId);
  const [textFilter, setTextFilter] = useState<string>("");
  const [errorsOnly, setErrorsOnly] = useState<boolean>(false);
  const [groupBy, setGroupBy] = useState<"session" | "user">("session");
  const [sessionSort, toggleSessionSort] = useSort<"last_seen" | "cost" | "tokens" | "events" | "errors" | "agents">({ key: "last_seen", dir: "desc" });
  const [userSort, toggleUserSort] = useSort<"user" | "sessions" | "events" | "tokens" | "cost" | "errors" | "last_seen">({ key: "cost", dir: "desc" });
  const [text, setText] = useState("");
  const [offset, setOffset] = useState(0);
  useEffect(() => {
    const t = setTimeout(() => setText(textFilter.trim()), 300);
    return () => clearTimeout(t);
  }, [textFilter]);
  useEffect(() => setOffset(0), [days, userIdFilter, appIdFilter, text, errorsOnly, groupBy, sessionSort, userSort]);
  const q = useSessionsPage({
    days,
    userId: userIdFilter || undefined,
    appId: appIdFilter || undefined,
    q: text || undefined,
    errorsOnly,
    group: groupBy,
    sort: groupBy === "user" ? (userSort.key === "user" ? { key: "last_seen", dir: userSort.dir } : userSort) : sessionSort,
    offset,
    limit: PAGE,
  });
  const userDir = useUserDirectory();
  const apps = useUsageByApp(days, 200);
  const appOptions = (apps.data?.apps ?? []).map((a) => ({ value: a.app_id, label: a.app_id }));
  const userOptions = Array.from(userDir.data?.entries() ?? [])
    .map(([id, u]) => ({ value: id, label: u.email || u.display_name || id }))
    .sort((x, y) => x.label.localeCompare(y.label));
  const sessions = q.data?.sessions ?? [];
  const byUserSorted = (q.data?.users ?? []).map((u) => ({ ...u, user_id: u.user_id || "unknown", email: (u.user_id && userDir.data?.get(u.user_id)?.email) || u.user_id || "unknown" }));
  const pager = (
    <div className="px-3 pb-3">
      <Pager page={offset / PAGE + 1} hasPrevious={offset > 0} hasNext={!!q.data?.has_more} loading={q.isFetching} onPrevious={() => setOffset((o) => Math.max(0, o - PAGE))} onNext={() => setOffset((o) => o + PAGE)} />
    </div>
  );

  return (
    <PageContainer className="max-w-[1600px]">
      <SectionHeader
        title="Sessions"
        description={
          userIdFilter
            ? `Sessions of user ${userIdFilter.slice(0, 12)}...`
            : appIdFilter
              ? `Sessions on app ${appIdFilter}`
              : "Most recent first."
        }
        action={
          <div className="flex items-center gap-2">
            <div className="flex overflow-hidden rounded-md border border-border/40">
              <Button
                variant={groupBy === "session" ? "default" : "ghost"}
                size="sm"
                className="gap-1 rounded-none font-mono text-xs"
                onClick={() => setGroupBy("session")}
              >
                <MessagesSquare className="h-3 w-3" /> by session
              </Button>
              <Button
                variant={groupBy === "user" ? "default" : "ghost"}
                size="sm"
                className="gap-1 rounded-none font-mono text-xs"
                onClick={() => setGroupBy("user")}
              >
                <Users className="h-3 w-3" /> by user
              </Button>
            </div>
            {groupBy === "user" ? (
              <ExportButton
                rows={byUserSorted}
                filename={`sessions-user-${days}d`}
                columns={[
                      { key: "user_id", label: "user_id" },
                      { key: "email", label: "email" },
                      { key: "sessions", label: "sessions" },
                      { key: "events", label: "events" },
                      { key: "prompt_tokens", label: "prompt_tokens" },
                      { key: "completion_tokens", label: "completion_tokens" },
                      { key: "cost_usd", label: "cost_usd" },
                      { key: "errors", label: "errors" },
                      { key: "first_seen_at", label: "first_seen_at" },
                      { key: "last_seen_at", label: "last_seen_at" },
                    ]}
              />
            ) : (
              <ExportButton
                rows={sessions}
                filename={`sessions-session-${days}d`}
                columns={[
                      { key: "session_id", label: "session_id" },
                      { key: "app_id", label: "app_id" },
                      { key: "user_id", label: "user_id" },
                      { key: "events", label: "events" },
                      { key: "distinct_agents", label: "agents" },
                      { key: "prompt_tokens", label: "prompt_tokens" },
                      { key: "completion_tokens", label: "completion_tokens" },
                      { key: "cost_usd", label: "cost_usd" },
                      { key: "cache_hits", label: "cache_hits" },
                      { key: "failovers", label: "failovers" },
                      { key: "errors", label: "errors" },
                      { key: "first_seen_at", label: "first_seen_at" },
                      { key: "last_seen_at", label: "last_seen_at" },
                    ]}
              />
            )}
            <Select value={String(days)} onValueChange={(v) => setDays(Number(v))}>
              <SelectTrigger className="h-8 w-32 font-mono text-xs">
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                {PERIODS.map((p) => <SelectItem key={p.days} value={String(p.days)}>{p.label}</SelectItem>)}
              </SelectContent>
            </Select>
          </div>
        }
      />

      <div className="mb-4 flex flex-wrap items-end gap-2">
        <div className="flex min-w-[220px] max-w-md flex-1 flex-col gap-1">
          <label htmlFor="sessions-text" className="font-mono text-[10px] uppercase tracking-wider text-muted-foreground">search</label>
          <div className="relative">
            <Search className="absolute left-2 top-1/2 h-3.5 w-3.5 -translate-y-1/2 text-muted-foreground" />
            <Input
              id="sessions-text"
              placeholder="session, app or user…"
              value={textFilter}
              onChange={(e) => setTextFilter(e.target.value)}
              className="h-8 pl-7 pr-8 font-mono text-xs"
            />
            {textFilter && (
              <Button variant="ghost" size="sm" onClick={() => setTextFilter("")} className="absolute right-1 top-1/2 h-6 w-6 -translate-y-1/2 p-0" aria-label="Clear the search">
                <X className="h-3 w-3" />
              </Button>
            )}
          </div>
        </div>
        <SearchPicker label="user" placeholder="Any user" options={userOptions} value={userIdFilter} onSelect={setUserIdFilter} />
        <SearchPicker label="app" placeholder="Any app" options={appOptions} value={appIdFilter} onSelect={setAppIdFilter} />
        <div className="flex flex-col gap-1">
          <span aria-hidden className="font-mono text-[10px] uppercase tracking-wider text-muted-foreground">status</span>
          <Button variant={errorsOnly ? "default" : "outline"} aria-pressed={errorsOnly} onClick={() => setErrorsOnly(!errorsOnly)} className="h-8 gap-1 px-3 font-mono text-xs font-normal">
            <AlertTriangle className="h-3 w-3" />
            With errors
          </Button>
        </div>
        {(textFilter || userIdFilter || appIdFilter || errorsOnly) && (
          <span className="font-mono text-xs text-muted-foreground">
            {groupBy === "user" ? byUserSorted.length : sessions.length}{q.data?.has_more ? "+" : ""} on this page
          </span>
        )}
      </div>

      {q.isLoading ? (
        <div className="mt-4 space-y-2">
          {Array.from({ length: 8 }).map((_, i) => (
            <div key={i} className="h-10 animate-pulse rounded bg-muted/40" />
          ))}
        </div>
      ) : (groupBy === "user" ? byUserSorted.length : sessions.length) === 0 ? (
        <div className="mt-4 rounded-md border border-border/30 bg-card/20 p-6 text-center font-mono text-xs text-muted-foreground">
          No sessions in the last {days} day{days !== 1 ? "s" : ""}.
        </div>
      ) : groupBy === "user" ? (
        <div className="overflow-hidden rounded-xl border border-border bg-card">
          {((pageRows) => (
          <TableScroll surface={false}>
            <table className="w-full text-sm">
              <thead className="text-left text-xs text-muted-foreground">
                <tr className="border-b border-border">
                  <SortHeader label="User" sortKey="user" sort={userSort} onSort={toggleUserSort} />
                  <SortHeader label="Conversations" sortKey="sessions" sort={userSort} onSort={toggleUserSort} align="right" />
                  <SortHeader label="Calls" sortKey="events" sort={userSort} onSort={toggleUserSort} align="right" />
                  <SortHeader label="Tokens" sortKey="tokens" sort={userSort} onSort={toggleUserSort} align="right" />
                  <SortHeader label="Cost" sortKey="cost" sort={userSort} onSort={toggleUserSort} align="right" />
                  <SortHeader label="Errors" sortKey="errors" sort={userSort} onSort={toggleUserSort} align="right" />
                  <SortHeader label="Last activity" sortKey="last_seen" sort={userSort} onSort={toggleUserSort} align="right" />
                </tr>
              </thead>
              <tbody>
                {pageRows.map((g) => (
                  <tr key={g.user_id} className="border-b border-border/60 hover:bg-muted/40">
                    <td className="px-3 py-2.5">{g.user_id !== "unknown" ? <UserCell user_id={g.user_id} variant="email" /> : <span className="text-muted-foreground">unknown</span>}</td>
                    <td className="px-3 py-2.5 text-right tabular-nums">{g.sessions}</td>
                    <td className="px-3 py-2.5 text-right tabular-nums">{g.events.toLocaleString()}</td>
                    <td className="px-3 py-2.5 text-right tabular-nums">{fmtBigInt(g.prompt_tokens + g.completion_tokens)}</td>
                    <td className="px-3 py-2.5 text-right tabular-nums">{usd(g.cost_usd)}</td>
                    <td className={cn("px-3 py-2.5 text-right tabular-nums", g.errors > 0 ? "text-destructive" : "text-muted-foreground")}>{g.errors}</td>
                    <td className="whitespace-nowrap px-3 py-2.5 text-right tabular-nums text-muted-foreground">{g.last_seen_at ? new Date(g.last_seen_at).toLocaleString() : "—"}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </TableScroll>
          ))(byUserSorted)}
          {pager}
        </div>
      ) : (
        <div className="overflow-hidden rounded-xl border border-border bg-card">
          {((pageRows) => (
          <TableScroll surface={false}>
            <table className="w-full text-sm">
              <thead className="text-left text-xs text-muted-foreground">
                <tr className="border-b border-border">
                  <th className="px-3 py-2 font-normal">Conversation</th>
                  <th className="px-3 py-2 font-normal">User</th>
                  <th className="px-3 py-2 font-normal">App</th>
                  <SortHeader label="Calls" sortKey="events" sort={sessionSort} onSort={toggleSessionSort} align="right" />
                  <SortHeader label="Agents" sortKey="agents" sort={sessionSort} onSort={toggleSessionSort} align="right" />
                  <SortHeader label="Tokens" sortKey="tokens" sort={sessionSort} onSort={toggleSessionSort} align="right" />
                  <SortHeader label="Cost" sortKey="cost" sort={sessionSort} onSort={toggleSessionSort} align="right" />
                  <SortHeader label="Errors" sortKey="errors" sort={sessionSort} onSort={toggleSessionSort} align="right" />
                  <SortHeader label="Last activity" sortKey="last_seen" sort={sessionSort} onSort={toggleSessionSort} align="right" />
                </tr>
              </thead>
              <tbody>
                {pageRows.map((s) => (
                  <tr key={s.session_id} className="border-b border-border/60 hover:bg-muted/40">
                    <td className="px-3 py-2.5">
                      <Link to={`/sessions/${encodeURIComponent(s.session_id)}`} className="inline-flex items-center gap-1.5 font-mono text-xs text-primary hover:underline" title={s.session_id}>
                        <MessagesSquare className="h-3.5 w-3.5 shrink-0" />
                        {s.session_id.slice(0, 8)}
                      </Link>
                    </td>
                    <td className="max-w-[220px] truncate px-3 py-2.5">{s.user_id ? <UserCell user_id={s.user_id} variant="email" /> : <span className="text-muted-foreground">—</span>}</td>
                    <td className="max-w-[220px] truncate px-3 py-2.5 text-muted-foreground" title={s.app_id ?? undefined}>
                      {s.app_id ? <Link to={`/apps/${encodeURIComponent(s.app_id)}`} className="hover:text-foreground hover:underline">{s.app_id}</Link> : "—"}
                    </td>
                    <td className="px-3 py-2.5 text-right tabular-nums">{s.events.toLocaleString()}</td>
                    <td className="px-3 py-2.5 text-right tabular-nums">{s.distinct_agents}</td>
                    <td className="px-3 py-2.5 text-right tabular-nums">{fmtBigInt(s.prompt_tokens + s.completion_tokens)}</td>
                    <td className="px-3 py-2.5 text-right tabular-nums">{usd(s.cost_usd)}</td>
                    <td className={cn("px-3 py-2.5 text-right tabular-nums", s.errors > 0 ? "text-destructive" : "text-muted-foreground")}>{s.errors}</td>
                    <td className="whitespace-nowrap px-3 py-2.5 text-right tabular-nums text-muted-foreground">{s.last_seen_at ? new Date(s.last_seen_at).toLocaleString() : "—"}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </TableScroll>
          ))(sessions)}
          {pager}
        </div>
      )}
    </PageContainer>
  );
}

function fmtBigInt(n: number): string {
  if (n >= 1e9) return `${(n / 1e9).toFixed(1)}B`;
  if (n >= 1e6) return `${(n / 1e6).toFixed(1)}M`;
  if (n >= 1e3) return `${(n / 1e3).toFixed(1)}k`;
  return String(Math.round(n));
}

