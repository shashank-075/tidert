import { useState } from "react";
import { KeyRound, Trash2, Filter, AlertTriangle } from "lucide-react";
import { UserCell } from "@/components/admin/UserCell";
import { Button } from "@/components/ui/button";
import { Badge } from "@/components/ui/badge";
import { Input } from "@/components/ui/input";
import { Switch } from "@/components/ui/switch";
import { Label } from "@/components/ui/label";
import { TableScroll } from "@/components/ui/table-scroll";
import { toast } from "@/components/ui/use-toast";
import { useUserDirectory } from "@/lib/api/auth";
import {
  useAdminApiKeys,
  useAdminRevokeApiKey,
  type AdminApiKey,
} from "@/lib/api/apiKeys";
import { Paged } from "@/components/admin/Paged";
import { SortHeader } from "@/components/admin/SortHeader";
import { useSort, useSorted } from "@/lib/sort";

function fmtTs(ts: string | null): string {
  if (!ts) return "-";
  const d = new Date(ts);
  if (Number.isNaN(d.getTime())) return "-";
  return d.toLocaleString();
}

function fmtNum(n: number): string {
  if (n >= 1_000_000) return `${(n / 1_000_000).toFixed(1)}M`;
  if (n >= 1_000) return `${(n / 1_000).toFixed(1)}k`;
  return n.toString();
}

function fmtCost(n: number): string {
  if (n === 0) return "$0";
  if (n < 0.01) return `<$0.01`;
  return `$${n.toFixed(2)}`;
}

function status(k: AdminApiKey): { label: string; variant: "default" | "secondary" | "destructive" | "outline" } {
  if (k.revoked_at) return { label: "revoked", variant: "destructive" };
  if (k.expires_at && new Date(k.expires_at) < new Date()) return { label: "expired", variant: "outline" };
  return { label: "active", variant: "default" };
}

export function AllApiKeys() {
  const [includeRevoked, setIncludeRevoked] = useState(false);
  const [search, setSearch] = useState("");
  const { data: keys, isLoading, error } = useAdminApiKeys({ include_revoked: includeRevoked });
  const revoke = useAdminRevokeApiKey();
  const dir = useUserDirectory();

  const [keySort, toggleKeySort] = useSort<"last_used" | "calls" | "tokens" | "cost">({ key: "cost", dir: "desc" });
  const filtered = (keys ?? []).filter((k) => {
    if (!search.trim()) return true;
    const q = search.trim().toLowerCase();
    const u = dir.data?.get(k.user_id);
    return (
      k.user_id.toLowerCase().includes(q) ||
      k.prefix.toLowerCase().includes(q) ||
      (k.name ?? "").toLowerCase().includes(q) ||
      (u?.email ?? "").toLowerCase().includes(q) ||
      (u?.display_name ?? "").toLowerCase().includes(q)
    );
  });
  const sorted = useSorted(filtered, keySort, keyValue);

  return (
    <>
      <div className="flex flex-wrap items-center gap-3">
        <div className="flex-1 min-w-[220px]">
          <Input
            placeholder="Filter by email, user_id, prefix, or name"
            value={search}
            onChange={(e) => setSearch(e.target.value)}
            aria-label="Filter API keys"
          />
        </div>
        <div className="flex items-center gap-2">
          <Switch
            id="include-revoked"
            checked={includeRevoked}
            onCheckedChange={setIncludeRevoked}
          />
          <Label htmlFor="include-revoked" className="text-xs">
            <Filter className="mr-1 inline h-3 w-3" />
            include revoked
          </Label>
        </div>
      </div>

      {error ? (
        <div className="mt-4 rounded-md border border-destructive/40 bg-destructive/5 p-4 text-sm">
          <AlertTriangle className="mr-2 inline h-4 w-4 text-destructive" />
          {(error as Error).message}
        </div>
      ) : isLoading ? (
        <div className="mt-4 font-mono text-xs text-muted-foreground">Loading...</div>
      ) : filtered.length === 0 ? (
        <div className="surface mt-4 rounded-lg p-8 text-center">
          <KeyRound className="mx-auto mb-2 h-8 w-8 text-muted-foreground/50" />
          <p className="font-mono text-xs text-muted-foreground">
            {keys?.length === 0
              ? "No API keys on the platform yet."
              : `No keys match "${search}".`}
          </p>
        </div>
      ) : (
        <Paged rows={sorted}>{(pageRows) => (
        <TableScroll maxHeight="70vh" className="mt-4">
          <table className="w-full text-sm">
            <thead className="sticky top-0 z-10 border-b border-border bg-muted/95 text-left font-mono text-[10px] uppercase tracking-wider text-muted-foreground backdrop-blur">
              <tr>
                <th className="px-4 py-3 min-w-[220px]">user</th>
                <th className="px-4 py-3 min-w-[140px]">name</th>
                <th className="px-4 py-3 min-w-[200px]">prefix</th>
                <th className="px-4 py-3 min-w-[160px]">scopes</th>
                <th className="px-4 py-3 min-w-[110px]">status</th>
                <th className="px-4 py-3 min-w-[150px]">created</th>
                <SortHeader label="last used" sortKey="last_used" sort={keySort} onSort={toggleKeySort} className="px-4 py-3" />
                <SortHeader label="calls 30d" sortKey="calls" sort={keySort} onSort={toggleKeySort} align="right" className="px-4 py-3" />
                <SortHeader label="tokens 30d" sortKey="tokens" sort={keySort} onSort={toggleKeySort} align="right" className="px-4 py-3" />
                <SortHeader label="cost 30d" sortKey="cost" sort={keySort} onSort={toggleKeySort} align="right" className="px-4 py-3" />
                <th className="px-4 py-3 min-w-[80px] text-right">actions</th>
              </tr>
            </thead>
            <tbody className="divide-y divide-border">
              {pageRows.map((k) => {
                const st = status(k);
                const isRevoked = !!k.revoked_at;
                return (
                  <tr key={k.id} className="hover:bg-muted/30">
                    <td className="px-4 py-3">
                      <UserCell user_id={k.user_id} variant="compact" />
                    </td>
                    <td className="px-4 py-3 text-xs" title={k.name}>
                      {k.name || <span className="text-muted-foreground">-</span>}
                    </td>
                    <td className="px-4 py-3 font-mono text-xs" title={k.prefix}>
                      {k.prefix}
                    </td>
                    <td className="px-4 py-3">
                      <div className="flex flex-wrap gap-1">
                        {k.scopes.map((s) => (
                          <Badge key={s} variant="secondary" className="font-mono text-[9px]">
                            {s}
                          </Badge>
                        ))}
                      </div>
                    </td>
                    <td className="px-4 py-3">
                      <Badge variant={st.variant} className="font-mono text-[10px]">
                        {st.label}
                      </Badge>
                    </td>
                    <td className="px-4 py-3 font-mono text-xs text-muted-foreground">
                      {fmtTs(k.created_at)}
                    </td>
                    <td className="px-4 py-3 font-mono text-xs text-muted-foreground">
                      {fmtTs(k.last_used_at)}
                    </td>
                    <td className="px-4 py-3 text-right font-mono text-xs">
                      {fmtNum(k.total_calls)}
                    </td>
                    <td className="px-4 py-3 text-right font-mono text-xs">
                      {fmtNum(k.total_tokens)}
                    </td>
                    <td className="px-4 py-3 text-right font-mono text-xs">
                      {fmtCost(k.total_cost_usd)}
                    </td>
                    <td className="px-4 py-3 text-right">
                      {!isRevoked && (
                        <Button
                          size="icon"
                          variant="ghost"
                          className="h-7 w-7 text-destructive hover:text-destructive"
                          aria-label={`Revoke key ${k.prefix} owned by ${dir.data?.get(k.user_id)?.email ?? k.user_id}`}
                          title={`Revoke key ${k.prefix} (owned by ${dir.data?.get(k.user_id)?.email ?? k.user_id})`}
                          disabled={revoke.isPending}
                          onClick={async () => {
                            if (
                              !confirm(
                                `Revoke key "${k.name || k.prefix}" owned by ${dir.data?.get(k.user_id)?.email ?? k.user_id}? This stops trusting it immediately.`,
                              )
                            )
                              return;
                            try {
                              await revoke.mutateAsync(k.id);
                              toast({ title: "Revoked", description: `${k.prefix} disabled` });
                            } catch (exc) {
                              toast({
                                title: "Revoke failed",
                                description: (exc as Error).message,
                                variant: "destructive",
                              });
                            }
                          }}
                        >
                          <Trash2 className="h-3.5 w-3.5" />
                        </Button>
                      )}
                    </td>
                  </tr>
                );
              })}
            </tbody>
          </table>
        </TableScroll>
        )}</Paged>
      )}
    </>
  );
}

function keyValue(k: AdminApiKey, key: "last_used" | "calls" | "tokens" | "cost"): number | string | null {
  switch (key) {
    case "last_used": return k.last_used_at;
    case "calls": return k.total_calls;
    case "tokens": return k.total_tokens;
    default: return k.total_cost_usd;
  }
}

