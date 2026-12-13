import { useMemo, useState } from "react";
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
import { useUsageByApp, useUsageSessionsList } from "@/lib/api/usage";
import { SearchPicker } from "@/components/admin/SearchPicker";
import { PERIODS } from "@/components/admin/PeriodPicker";
import { useUserDirectory } from "@/lib/api/auth";
import { Paged } from "@/components/admin/Paged";

/**
 * Recent sessions index. Click a session -> SessionDetail timeline.
 * Optional ?user_id=X or ?app_id=Y query filters.
 */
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
  const apps = useUsageByApp(days, 200);
  const appOptions = (apps.data?.apps ?? []).map((a) => ({ value: a.app_id, label: a.app_id }));
  const q = useUsageSessionsList(
    days, 200,
    userIdFilter || undefined,
    appIdFilter || undefined,
  );
  const userDir = useUserDirectory();
  const userOptions = Array.from(userDir.data?.entries() ?? [])
    .map(([id, u]) => ({ value: id, label: u.email || u.display_name || id }))
    .sort((x, y) => x.label.localeCompare(y.label));

  const sessions = useMemo(() => {
    const all = q.data?.sessions ?? [];
    const f = textFilter.trim().toLowerCase();
    return all.filter((s) => {
      if (errorsOnly && s.errors === 0) return false;
      if (!f) return true;
      const email = (s.user_id && userDir.data?.get(s.user_id)?.email) || "";
      return (
        s.session_id.toLowerCase().includes(f)
        || (s.app_id || "").toLowerCase().includes(f)
        || (s.user_id || "").toLowerCase().includes(f)
        || email.toLowerCase().includes(f)
      );
    });
  }, [q.data, textFilter, errorsOnly, userDir.data]);

  type UserGroup = {
    user_id: string;
    email: string;
    sessions: number;
    events: number;
    prompt_tokens: number;
    completion_tokens: number;
    cost_usd: number;
    errors: number;
    first_seen_at: string | null;
    last_seen_at: string | null;
  };

  const byUser = useMemo<UserGroup[]>(() => {
    const groups = new Map<string, UserGroup>();
    for (const s of sessions) {
      const uid = s.user_id || "unknown";
      const g = groups.get(uid) ?? {
        user_id: uid,
        email: (uid !== "unknown" && userDir.data?.get(uid)?.email) || uid,
        sessions: 0,
        events: 0,
        prompt_tokens: 0,
        completion_tokens: 0,
        cost_usd: 0,
        errors: 0,
        first_seen_at: null,
        last_seen_at: null,
      };
      g.sessions += 1;
      g.events += s.events;
      g.prompt_tokens += s.prompt_tokens;
      g.completion_tokens += s.completion_tokens;
      g.cost_usd += s.cost_usd;
      g.errors += s.errors;
      if (s.first_seen_at && (!g.first_seen_at || s.first_seen_at < g.first_seen_at)) g.first_seen_at = s.first_seen_at;
      if (s.last_seen_at && (!g.last_seen_at || s.last_seen_at > g.last_seen_at)) g.last_seen_at = s.last_seen_at;
      groups.set(uid, g);
    }
    return Array.from(groups.values()).sort((a, b) => b.cost_usd - a.cost_usd);
  }, [sessions, userDir.data]);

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
                rows={byUser}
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
            {sessions.length} match{sessions.length !== 1 ? "es" : ""}
          </span>
        )}
      </div>

      {q.isLoading ? (
        <div className="mt-4 space-y-2">
          {Array.from({ length: 8 }).map((_, i) => (
            <div key={i} className="h-10 animate-pulse rounded bg-muted/40" />
          ))}
        </div>
      ) : sessions.length === 0 ? (
        <div className="mt-4 rounded-md border border-border/30 bg-card/20 p-6 text-center font-mono text-xs text-muted-foreground">
          No sessions in the last {days} day{days !== 1 ? "s" : ""}.
        </div>
      ) : groupBy === "user" ? (
        <TableScroll
          maxHeight="70vh"
          surface={false}
          className="mt-4 rounded-lg border border-border/40 bg-card/30"
        >
          <Paged rows={byUser}>{(pageRows) => (
          <table className="w-full table-fixed text-base">
            <thead className="sticky top-0 z-10 bg-card/95 backdrop-blur">
              <tr className="border-b border-border/30 text-left font-mono text-xs uppercase tracking-wider text-muted-foreground">
                <th className="w-[22%] px-4 py-3 font-normal">user</th>
                <th className="w-[7%] px-4 py-3 text-right font-normal">sessions</th>
                <th className="w-[7%] px-4 py-3 text-right font-normal">events</th>
                <th className="w-[11%] px-4 py-3 text-right font-normal">tokens in</th>
                <th className="w-[11%] px-4 py-3 text-right font-normal">tokens out</th>
                <th className="w-[9%] px-4 py-3 text-right font-normal">cost</th>
                <th className="w-[6%] px-4 py-3 text-right font-normal">errors</th>
                <th className="w-[13%] px-4 py-3 text-right font-normal">started</th>
                <th className="w-[14%] px-4 py-3 text-right font-normal">last seen</th>
              </tr>
            </thead>
            <tbody className="font-mono text-sm">
              {pageRows.map((g) => (
                <tr key={g.user_id} className="border-b border-border/10 hover:bg-muted/20">
                  <td className="px-4 py-2.5">
                    {g.user_id !== "unknown" ? (
                      <UserCell user_id={g.user_id} variant="email" />
                    ) : <span className="text-muted-foreground">unknown</span>}
                  </td>
                  <td className="px-4 py-2 text-right">{g.sessions}</td>
                  <td className="px-4 py-2 text-right">{g.events}</td>
                  <td className="px-4 py-2 text-right">{fmtBigInt(g.prompt_tokens)}</td>
                  <td className="px-4 py-2 text-right">{fmtBigInt(g.completion_tokens)}</td>
                  <td className="px-4 py-2 text-right">${g.cost_usd.toFixed(2)}</td>
                  <td className="px-4 py-2 text-right">
                    {g.errors > 0 ? (
                      <Badge variant="destructive" className="font-mono text-[9px]">{g.errors}</Badge>
                    ) : <span className="text-muted-foreground">0</span>}
                  </td>
                  <td className="px-4 py-2 text-right text-muted-foreground">
                    {g.first_seen_at ? new Date(g.first_seen_at).toLocaleString() : "-"}
                  </td>
                  <td className="px-4 py-2 text-right text-muted-foreground">
                    {g.last_seen_at ? new Date(g.last_seen_at).toLocaleString() : "-"}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
          )}</Paged>
        </TableScroll>
      ) : (
        <TableScroll
          maxHeight="70vh"
          surface={false}
          className="mt-4 rounded-lg border border-border/40 bg-card/30"
        >
          <Paged rows={sessions}>{(pageRows) => (
          <table className="w-full table-fixed text-base">
            <thead className="sticky top-0 z-10 bg-card/95 backdrop-blur">
              <tr className="border-b border-border/30 text-left font-mono text-xs uppercase tracking-wider text-muted-foreground">
                <th className="w-[12%] px-4 py-3 font-normal">session</th>
                <th className="w-[9%] px-4 py-3 font-normal">app</th>
                <th className="w-[15%] px-4 py-3 font-normal">user</th>
                <th className="w-[5%] px-4 py-3 text-right font-normal">events</th>
                <th className="w-[5%] px-4 py-3 text-right font-normal">agents</th>
                <th className="w-[8%] px-4 py-3 text-right font-normal">tokens in</th>
                <th className="w-[8%] px-4 py-3 text-right font-normal">tokens out</th>
                <th className="w-[6%] px-4 py-3 text-right font-normal">cost</th>
                <th className="w-[8%] px-4 py-3 font-normal">flags</th>
                <th className="w-[12%] px-4 py-3 text-right font-normal">started</th>
                <th className="w-[12%] px-4 py-3 text-right font-normal">last seen</th>
              </tr>
            </thead>
            <tbody className="font-mono text-sm">
              {pageRows.map((s) => (
                <tr key={s.session_id} className="border-b border-border/10 hover:bg-muted/20">
                  <td className="max-w-0 truncate px-4 py-2.5" title={s.session_id}>
                    <Link
                      to={`/sessions/${encodeURIComponent(s.session_id)}`}
                      className="inline-flex items-center gap-1 text-primary hover:underline"
                    >
                      <MessagesSquare className="h-3 w-3 shrink-0" />
                      <span className="truncate">{s.session_id}</span>
                    </Link>
                  </td>
                  <td className="whitespace-normal break-words px-4 py-2.5">
                    {s.app_id ? (
                      <Link to={`/apps/${encodeURIComponent(s.app_id)}`} className="text-primary hover:underline">
                        {s.app_id}
                      </Link>
                    ) : <span className="text-muted-foreground">-</span>}
                  </td>
                  <td className="px-4 py-2 text-muted-foreground">
                    {s.user_id ? (
                      <UserCell user_id={s.user_id} variant="email" />
                    ) : "-"}
                  </td>
                  <td className="px-4 py-2 text-right">{s.events}</td>
                  <td className="px-4 py-2 text-right">{s.distinct_agents}</td>
                  <td className="px-4 py-2 text-right">{fmtBigInt(s.prompt_tokens)}</td>
                  <td className="px-4 py-2 text-right">{fmtBigInt(s.completion_tokens)}</td>
                  <td className="px-4 py-2 text-right">${s.cost_usd.toFixed(2)}</td>
                  <td className="px-4 py-2.5">
                    <div className="flex flex-wrap gap-1">
                      {s.cache_hits > 0 && (
                        <Badge variant="default" className="font-mono text-[9px]">
                          <Database className="mr-0.5 h-2.5 w-2.5" />{s.cache_hits}
                        </Badge>
                      )}
                      {s.failovers > 0 && (
                        <Badge variant="secondary" className="font-mono text-[9px]">
                          <Network className="mr-0.5 h-2.5 w-2.5" />{s.failovers}
                        </Badge>
                      )}
                      {s.errors > 0 && (
                        <Badge variant="destructive" className="font-mono text-[9px]">
                          <AlertTriangle className="mr-0.5 h-2.5 w-2.5" />{s.errors}
                        </Badge>
                      )}
                    </div>
                  </td>
                  <td className="px-4 py-2 text-right text-muted-foreground">
                    {s.first_seen_at ? new Date(s.first_seen_at).toLocaleString() : "-"}
                  </td>
                  <td className="px-4 py-2 text-right text-muted-foreground">
                    {s.last_seen_at ? new Date(s.last_seen_at).toLocaleString() : "-"}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
          )}</Paged>
        </TableScroll>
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
