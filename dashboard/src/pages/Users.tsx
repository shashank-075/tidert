import { useState } from "react";
import { useNavigate } from "react-router-dom";
import { useQueryClient } from "@tanstack/react-query";
import { ChevronLeft, ChevronRight, Search, UserRound } from "lucide-react";
import { PageContainer, SectionHeader } from "@/components/admin/Primitives";
import { ExportButton } from "@/components/admin/ExportButton";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Checkbox } from "@/components/ui/checkbox";
import { Badge } from "@/components/ui/badge";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";
import { toast } from "@/components/ui/use-toast";
import { useAdminUsers } from "@/lib/api/auth";
import { usePlans } from "@/lib/api/plans";
import { api, GatewayApiError } from "@/lib/api/client";

const PAGE_SIZE = 25;

function when(iso: string): string {
  return new Date(iso).toLocaleString();
}

export default function Users() {
  const nav = useNavigate();
  const qc = useQueryClient();
  const [draft, setDraft] = useState("");
  const [q, setQ] = useState("");
  const [page, setPage] = useState(0);
  const [openId, setOpenId] = useState("");
  const [selected, setSelected] = useState<Set<string>>(new Set());
  const [planForSelected, setPlanForSelected] = useState("");
  const [busy, setBusy] = useState(false);
  const list = useAdminUsers({ q, limit: PAGE_SIZE, offset: page * PAGE_SIZE });
  const plans = usePlans();
  const users = list.data?.users ?? [];

  const toggle = (id: string) =>
    setSelected((s) => {
      const n = new Set(s);
      if (n.has(id)) n.delete(id);
      else n.add(id);
      return n;
    });

  const assignPlan = async () => {
    if (!planForSelected || selected.size === 0) return;
    setBusy(true);
    let failed = 0;
    for (const id of selected) {
      try {
        await api(`/admin/quota/users/${encodeURIComponent(id)}`, { method: "PUT", body: { plan_id: planForSelected } });
      } catch {
        failed++;
      }
    }
    setBusy(false);
    qc.invalidateQueries({ queryKey: ["users"] });
    toast({
      title: failed ? `Plan set for ${selected.size - failed} of ${selected.size} users` : `Plan set for ${selected.size} users`,
      variant: failed ? "destructive" : undefined,
    });
    if (!failed) setSelected(new Set());
  };

  return (
    <PageContainer>
      <SectionHeader
        docs="monitor#users"
        title="Users"
        description="Everyone the gateway served."
        action={
          <ExportButton
            rows={users}
            filename="users"
            columns={[
              { key: "id", label: "user_id" },
              { key: "email", label: "email" },
              { key: "display_name", label: "name" },
              { key: "plan_id", label: "plan" },
              { key: "wallet_usd", label: "wallet_usd" },
              { key: "first_seen_at", label: "first_seen_at" },
              { key: "last_seen_at", label: "last_seen_at" },
            ]}
          />
        }
      />

      <div className="mb-4 flex flex-wrap items-center gap-3">
        <form
          className="flex flex-1 items-center gap-2"
          onSubmit={(e) => {
            e.preventDefault();
            setPage(0);
            setQ(draft.trim());
          }}
        >
          <div className="relative flex-1">
            <Search className="absolute left-2.5 top-2.5 h-4 w-4 text-muted-foreground" />
            <Input className="pl-8" value={draft} onChange={(e) => setDraft(e.target.value)} placeholder="Search by id, email or name" />
          </div>
          <Button type="submit" variant="outline">Search</Button>
        </form>
        <form
          className="flex items-center gap-2"
          onSubmit={(e) => {
            e.preventDefault();
            if (openId.trim()) nav(`/users/${encodeURIComponent(openId.trim())}`);
          }}
        >
          <Input className="w-56 font-mono text-xs" value={openId} onChange={(e) => setOpenId(e.target.value)} placeholder="Open a user by id" />
          <Button type="submit" variant="outline" size="icon" aria-label="Open">
            <UserRound className="h-4 w-4" />
          </Button>
        </form>
      </div>

      {selected.size > 0 && (
        <div className="mb-3 flex flex-wrap items-center gap-3 rounded-md border border-border bg-muted/40 px-3 py-2 text-sm">
          <span>{selected.size} selected</span>
          <Select value={planForSelected} onValueChange={setPlanForSelected}>
            <SelectTrigger className="h-[34px] w-48"><SelectValue placeholder="Plan" /></SelectTrigger>
            <SelectContent>
              {(plans.data ?? []).map((p) => (
                <SelectItem key={p.id} value={p.id}>{p.name}</SelectItem>
              ))}
            </SelectContent>
          </Select>
          <Button size="sm" disabled={!planForSelected || busy} onClick={assignPlan}>Assign plan</Button>
          <Button size="sm" variant="ghost" onClick={() => setSelected(new Set())}>Clear</Button>
        </div>
      )}

      <div className="surface overflow-hidden rounded-xl border border-border">
        <Table>
          <TableHeader>
            <TableRow>
              <TableHead className="w-8" />
              <TableHead>User</TableHead>
              <TableHead>Plan</TableHead>
              <TableHead className="text-right">Wallet</TableHead>
              <TableHead>First seen</TableHead>
              <TableHead>Last seen</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {list.isLoading && (
              <TableRow><TableCell colSpan={6} className="py-10 text-center text-sm text-muted-foreground">Loading…</TableCell></TableRow>
            )}
            {list.error && (
              <TableRow>
                <TableCell colSpan={6} className="py-10 text-center text-sm text-destructive">
                  {list.error instanceof GatewayApiError ? list.error.message : "The gateway did not answer."}
                </TableCell>
              </TableRow>
            )}
            {!list.isLoading && !list.error && users.length === 0 && (
              <TableRow><TableCell colSpan={6} className="py-10 text-center text-sm text-muted-foreground">{q ? "No user matches." : "No user has called the gateway yet."}</TableCell></TableRow>
            )}
            {users.map((u) => (
              <TableRow key={u.id} className="cursor-pointer" onClick={() => nav(`/users/${encodeURIComponent(u.id)}`)}>
                <TableCell onClick={(e) => e.stopPropagation()}>
                  <Checkbox checked={selected.has(u.id)} onCheckedChange={() => toggle(u.id)} aria-label={`select ${u.id}`} />
                </TableCell>
                <TableCell>
                  <div className="font-medium">{u.display_name || u.email || u.id}</div>
                  <div className="font-mono text-xs text-muted-foreground">{u.email && u.display_name ? `${u.email} · ${u.id}` : u.id}</div>
                </TableCell>
                <TableCell>{u.plan_id ? <Badge variant="secondary">{u.plan_id}</Badge> : <span className="text-muted-foreground">default</span>}</TableCell>
                <TableCell className="text-right tabular-nums">{u.wallet_usd > 0 ? `$${u.wallet_usd.toFixed(2)}` : "—"}</TableCell>
                <TableCell className="text-xs text-muted-foreground">{when(u.first_seen_at)}</TableCell>
                <TableCell className="text-xs text-muted-foreground">{when(u.last_seen_at)}</TableCell>
              </TableRow>
            ))}
          </TableBody>
        </Table>
      </div>

      <div className="mt-3 flex items-center justify-between text-xs text-muted-foreground">
        <span>{list.data ? `${list.data.total} users` : ""}</span>
        <div className="flex items-center gap-1">
          <Button variant="ghost" size="sm" disabled={page === 0} onClick={() => setPage((p) => p - 1)}><ChevronLeft className="h-4 w-4" /></Button>
          <span>page {page + 1}</span>
          <Button variant="ghost" size="sm" disabled={!list.data?.has_more} onClick={() => setPage((p) => p + 1)}><ChevronRight className="h-4 w-4" /></Button>
        </div>
      </div>
    </PageContainer>
  );
}
