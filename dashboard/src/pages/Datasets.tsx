import { useState } from "react";
import { Link, useNavigate, useParams } from "react-router-dom";
import { AlertTriangle, ArrowLeft, CheckCircle2, Database, Play, Plus, Trash2, Wrench } from "lucide-react";
import { toast } from "sonner";
import { PageContainer, SectionHeader } from "@/components/admin/Primitives";
import { Paged } from "@/components/admin/Paged";
import { Pager } from "@/components/admin/Pager";
import { TableEmpty, TableError, TableLoading } from "@/components/admin/TableStates";
import { Button } from "@/components/ui/button";
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog";
import { Sheet, SheetContent, SheetDescription, SheetHeader, SheetTitle } from "@/components/ui/sheet";
import {
  reasonLabel,
  useCreateDataset,
  useDataset,
  useDatasetCase,
  useDatasetCases,
  useDatasets,
  useDeleteCase,
  useDeleteDataset,
  type CaseStep,
  type CaseTurn,
  type DatasetCase,
} from "@/lib/api/datasets";
import { dur, usd } from "@/lib/traces/format";
import { StartReplayDialog } from "@/pages/Replays";
import { cn } from "@/lib/utils";

const field = "h-9 w-full rounded-md border border-input bg-background px-2.5 text-sm";

function NewDatasetDialog({ open, onClose }: { open: boolean; onClose: () => void }) {
  const [name, setName] = useState("");
  const [description, setDescription] = useState("");
  const create = useCreateDataset();
  const nav = useNavigate();
  return (
    <Dialog open={open} onOpenChange={(o) => { if (!o) { onClose(); create.reset(); } }}>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>New dataset</DialogTitle>
          <DialogDescription>A set of past conversations to replay on later versions of your agent.</DialogDescription>
        </DialogHeader>
        <form
          id="new-dataset"
          className="space-y-3"
          onSubmit={(e) => {
            e.preventDefault();
            if (!name.trim()) return;
            create.mutate({ name: name.trim(), description: description.trim() }, { onSuccess: (d) => { onClose(); nav(`/datasets/${d.id}`); } });
          }}
        >
          <label className="block text-sm">
            Name
            <input value={name} onChange={(e) => setName(e.target.value)} placeholder="Mail drafting" className={field} autoFocus />
          </label>
          <label className="block text-sm">
            What it checks (optional)
            <textarea value={description} onChange={(e) => setDescription(e.target.value)} rows={3} placeholder="Conversations where the agent drafts a mail to a contact" className="w-full rounded-md border border-input bg-background px-2.5 py-1.5 text-sm" />
          </label>
          {create.isError && <p className="text-sm text-destructive">{(create.error as Error).message}</p>}
        </form>
        <DialogFooter>
          <Button variant="outline" onClick={onClose}>Cancel</Button>
          <Button type="submit" form="new-dataset" disabled={!name.trim() || create.isPending}>{create.isPending ? "Creating…" : "Create"}</Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}

/** Datasets of frozen conversations, to replay on later versions and compare. */
export default function Datasets() {
  const q = useDatasets();
  const [creating, setCreating] = useState(false);
  const rows = q.data?.datasets ?? [];
  return (
    <PageContainer>
      <SectionHeader
        title="Datasets"
        description="Past conversations frozen as test cases, to replay on a new version of your agent and see whether it does better."
        action={<Button size="sm" onClick={() => setCreating(true)}><Plus className="mr-1 h-4 w-4" /> New dataset</Button>}
      />
      {q.isLoading ? <TableLoading rows={4} /> : q.error ? <TableError title="Could not load the datasets" onRetry={() => q.refetch()} /> : !rows.length ? (
        <TableEmpty
          title="No dataset yet"
          description="Create one, then add conversations from a trace, a session, a failure or a bad rating with “Add to a dataset”."
        />
      ) : (
        <div className="overflow-hidden rounded-xl border border-border bg-card">
          <Paged rows={rows}>{(page) => (
            <table className="w-full text-sm">
              <thead className="text-left text-xs text-muted-foreground">
                <tr className="border-b border-border">
                  <th className="px-3 py-2 font-normal">Dataset</th>
                  <th className="px-3 py-2 text-right font-normal">Cases</th>
                  <th className="px-3 py-2 text-right font-normal">Complete</th>
                  <th className="px-3 py-2 text-right font-normal">With runtime recording</th>
                  <th className="px-3 py-2 text-right font-normal">Updated</th>
                </tr>
              </thead>
              <tbody>
                {page.map((d) => (
                  <tr key={d.id} className="border-b border-border/60 hover:bg-muted/30">
                    <td className="px-3 py-2">
                      <Link to={`/datasets/${d.id}`} className="font-medium hover:underline">{d.name}</Link>
                      {d.description && <span className="block truncate text-xs text-muted-foreground">{d.description}</span>}
                    </td>
                    <td className="px-3 py-2 text-right tabular-nums">{d.cases.toLocaleString()}</td>
                    <td className="px-3 py-2 text-right tabular-nums">{d.complete_cases.toLocaleString()}</td>
                    <td className="px-3 py-2 text-right tabular-nums">{d.cases_with_events.toLocaleString()}</td>
                    <td className="whitespace-nowrap px-3 py-2 text-right text-xs tabular-nums text-muted-foreground">{new Date(d.updated_at).toLocaleString()}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          )}</Paged>
        </div>
      )}
      <NewDatasetDialog open={creating} onClose={() => setCreating(false)} />
    </PageContainer>
  );
}

function pretty(s: string): string {
  try {
    return JSON.stringify(JSON.parse(s), null, 2);
  } catch {
    return s;
  }
}

function StepCard({ s }: { s: CaseStep }) {
  return (
    <div className={cn("rounded-md border p-2", s.error ? "border-destructive/40 bg-destructive/5" : "border-border bg-muted/20")}>
      <div className="mb-1 flex items-center gap-1.5 text-xs">
        <Wrench className="h-3 w-3 text-muted-foreground" />
        <span className="font-mono font-medium">{s.tool}</span>
        {s.error && <span className="text-destructive">failed</span>}
        {s.missed && <span className="text-amber-400">result not kept</span>}
      </div>
      <pre className="max-h-40 overflow-auto whitespace-pre-wrap break-all font-mono text-[11px] text-muted-foreground">{pretty(s.args)}</pre>
      {s.result && <pre className={cn("mt-1.5 max-h-40 overflow-auto whitespace-pre-wrap break-all border-t border-border/60 pt-1.5 font-mono text-[11px]", s.error && "text-destructive")}>{pretty(s.result)}</pre>}
    </div>
  );
}

function TurnView({ t, n }: { t: CaseTurn; n: number }) {
  return (
    <section className="space-y-2" aria-label={`Turn ${n}`}>
      <div className="flex items-baseline justify-between text-xs text-muted-foreground">
        <span className="font-medium text-foreground">Turn {n}</span>
        <span className="tabular-nums">
          {t.model && <span className="font-mono">{t.model} · </span>}
          {t.model_calls} call{t.model_calls === 1 ? "" : "s"} · {dur(t.duration_ms)} · {usd(t.cost_usd)}
          {t.trace_id && <> · <Link to={`/traces/${t.trace_id}`} className="text-primary hover:underline">trace</Link></>}
        </span>
      </div>
      <div className="rounded-md bg-primary/10 px-3 py-2 text-sm whitespace-pre-wrap">{t.user || <span className="italic text-muted-foreground">user message not kept</span>}</div>
      {(t.steps ?? []).map((s, i) => <StepCard key={`${s.call_id ?? ""}${i}`} s={s} />)}
      <div className="rounded-md border border-border px-3 py-2 text-sm whitespace-pre-wrap">{t.answer || <span className="italic text-muted-foreground">no answer</span>}</div>
    </section>
  );
}

function CaseSheet({ dataset, c, onClose }: { dataset: number; c: DatasetCase | null; onClose: () => void }) {
  const q = useDatasetCase(dataset, c?.id);
  const view = q.data?.view;
  return (
    <Sheet open={!!c} onOpenChange={(o) => { if (!o) onClose(); }}>
      <SheetContent className="w-full overflow-y-auto sm:max-w-2xl">
        {c && (
          <>
            <SheetHeader>
              <SheetTitle className="pr-6">{c.title || c.session_id}</SheetTitle>
              <SheetDescription>
                {reasonLabel(c.reason)} · <Link to={`/sessions/${encodeURIComponent(c.session_id)}`} className="font-mono text-xs hover:underline">{c.session_id}</Link>
              </SheetDescription>
            </SheetHeader>
            <div className="mt-4 space-y-4">
              {c.note && <p className="rounded-md border border-border bg-muted/30 px-3 py-2 text-sm"><span className="text-muted-foreground">Note: </span>{c.note}</p>}
              {c.gaps.length > 0 && (
                <div className="rounded-md border border-amber-500/40 bg-amber-500/5 px-3 py-2 text-sm">
                  <p className="mb-1 flex items-center gap-1.5 font-medium text-amber-400"><AlertTriangle className="h-3.5 w-3.5" /> Not everything was kept</p>
                  <ul className="list-disc pl-5 text-xs text-muted-foreground">{c.gaps.map((g) => <li key={g}>{g}</li>)}</ul>
                </div>
              )}
              {q.isLoading ? <TableLoading rows={4} /> : q.error ? <TableError title="Could not load this case" onRetry={() => q.refetch()} /> : !view ? (
                <TableEmpty title="No turn kept" description="The gateway kept no model call content for this conversation. Turn content capture on, or have the runtime upload its recording." />
              ) : view.turns.map((t, i) => <TurnView key={t.trace_id ?? i} t={t} n={i + 1} />)}
            </div>
          </>
        )}
      </SheetContent>
    </Sheet>
  );
}

/** One dataset: its cases, newest first, and each case's frozen turns. */
export function DatasetDetail() {
  const { id: raw = "" } = useParams<{ id: string }>();
  const id = Number(raw) || 0;
  const nav = useNavigate();
  const d = useDataset(id);
  const [cursors, setCursors] = useState<number[]>([]);
  const q = useDatasetCases(id, cursors.at(-1));
  const [open, setOpen] = useState<DatasetCase | null>(null);
  const [confirmDelete, setConfirmDelete] = useState(false);
  const [replaying, setReplaying] = useState(false);
  const removeCase = useDeleteCase();
  const removeDataset = useDeleteDataset();
  const items = q.data?.items ?? [];
  return (
    <PageContainer>
      <div className="mb-3">
        <Button variant="ghost" size="sm" asChild><Link to="/datasets"><ArrowLeft className="mr-1 h-4 w-4" /> Datasets</Link></Button>
      </div>
      <SectionHeader
        title={d.data?.name ?? "Dataset"}
        description={d.data ? `${d.data.description ? `${d.data.description} · ` : ""}${d.data.cases} case${d.data.cases === 1 ? "" : "s"}, ${d.data.complete_cases} complete` : undefined}
        action={d.data && (
          <div className="flex gap-2">
            <Button size="sm" disabled={!d.data.cases} onClick={() => setReplaying(true)}><Play className="mr-1 h-4 w-4" /> Replay</Button>
            <Button variant="outline" size="sm" onClick={() => setConfirmDelete(true)}><Trash2 className="mr-1 h-4 w-4" /> Delete</Button>
          </div>
        )}
      />
      {d.error ? <TableEmpty title="No such dataset" description="It may have been deleted." /> : q.isLoading ? <TableLoading rows={6} /> : q.error ? <TableError title="Could not load the cases" onRetry={() => q.refetch()} /> : !items.length ? (
        <TableEmpty title="No case yet" description="Open a trace, a session, a failure or a bad rating and use “Add to a dataset”." />
      ) : (
        <div className="rounded-xl border border-border bg-card">
          <table className="w-full table-fixed text-sm">
            <thead className="text-left text-xs text-muted-foreground">
              <tr className="border-b border-border">
                <th className="px-3 py-2 font-normal">Case</th>
                <th className="w-48 px-3 py-2 font-normal">Why</th>
                <th className="w-20 px-3 py-2 text-right font-normal">Turns</th>
                <th className="w-24 px-3 py-2 text-right font-normal">Tool calls</th>
                <th className="w-24 px-3 py-2 text-right font-normal">Cost then</th>
                <th className="w-28 px-3 py-2 font-normal">Kept</th>
                <th className="w-10 px-3 py-2" />
              </tr>
            </thead>
            <tbody>
              {items.map((c) => (
                <tr key={c.id} className="cursor-pointer border-b border-border/60 hover:bg-muted/30" onClick={() => setOpen(c)}>
                  <td className="px-3 py-2">
                    <span className="block truncate font-medium">{c.title || c.session_id}</span>
                    <span className="block truncate text-xs text-muted-foreground">{c.app_id ? `${c.app_id} · ` : ""}{new Date(c.created_at).toLocaleString()}{c.note ? ` · ${c.note}` : ""}</span>
                  </td>
                  <td className="px-3 py-2 text-xs">{reasonLabel(c.reason)}</td>
                  <td className="px-3 py-2 text-right tabular-nums">{c.turns}</td>
                  <td className="px-3 py-2 text-right tabular-nums">{c.tool_calls}</td>
                  <td className="px-3 py-2 text-right tabular-nums">{usd(c.source_cost_usd)}</td>
                  <td className="px-3 py-2 text-xs">
                    {c.complete
                      ? <span className="inline-flex items-center gap-1 text-emerald-400"><CheckCircle2 className="h-3.5 w-3.5" /> complete</span>
                      : <span className="inline-flex items-center gap-1 text-amber-400" title={c.gaps.join("\n")}><AlertTriangle className="h-3.5 w-3.5" /> partial</span>}
                    {c.events_bytes > 0 && <span className="ml-1 inline-flex items-center text-muted-foreground" title="The runtime's own recording is stored"><Database className="h-3 w-3" /></span>}
                  </td>
                  <td className="px-3 py-2 text-right">
                    <button
                      type="button"
                      aria-label="Remove this case"
                      className="text-muted-foreground hover:text-destructive"
                      onClick={(e) => { e.stopPropagation(); removeCase.mutate({ dataset: id, id: c.id }, { onSuccess: () => toast.success("Case removed") }); }}
                    >
                      <Trash2 className="h-3.5 w-3.5" />
                    </button>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
          {(cursors.length > 0 || q.data?.next_before) && (
            <div className="px-3 pb-3">
              <Pager
                page={cursors.length + 1}
                hasPrevious={cursors.length > 0}
                hasNext={!!q.data?.next_before}
                loading={q.isFetching}
                onPrevious={() => setCursors(cursors.slice(0, -1))}
                onNext={() => q.data?.next_before && setCursors([...cursors, q.data.next_before])}
              />
            </div>
          )}
        </div>
      )}
      <CaseSheet dataset={id} c={open} onClose={() => setOpen(null)} />
      {replaying && <StartReplayDialog dataset={id} name={d.data?.name ?? "dataset"} open={replaying} onClose={() => setReplaying(false)} />}
      <Dialog open={confirmDelete} onOpenChange={setConfirmDelete}>
        <DialogContent>
          <DialogHeader>
            <DialogTitle>Delete {d.data?.name}?</DialogTitle>
            <DialogDescription>Its {d.data?.cases ?? 0} cases are deleted with it. The conversations themselves stay in the traces.</DialogDescription>
          </DialogHeader>
          <DialogFooter>
            <Button variant="outline" onClick={() => setConfirmDelete(false)}>Cancel</Button>
            <Button variant="destructive" disabled={removeDataset.isPending} onClick={() => removeDataset.mutate(id, { onSuccess: () => nav("/datasets") })}>Delete</Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </PageContainer>
  );
}
