import { useState } from "react";
import { Link } from "react-router-dom";
import { Database } from "lucide-react";
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/popover";
import { Button } from "@/components/ui/button";
import { REASONS, useAddCase, useCreateDataset, useDatasets, type CaseReason, type DatasetCase } from "@/lib/api/datasets";

const NEW = "__new__";

type Props = { sessionId?: string; traceId?: string; reason?: CaseReason; label?: string };

/** Freezes this conversation, or one of its turns, as a test case in a dataset, to replay it on later versions. */
export function AddToDataset({ label = "Add to a dataset", ...props }: Props) {
  const [open, setOpen] = useState(false);
  return (
    <Popover open={open} onOpenChange={setOpen}>
      <PopoverTrigger asChild>
        <button type="button" className="inline-flex items-center gap-1 hover:text-foreground"><Database className="h-3.5 w-3.5" /> {label}</button>
      </PopoverTrigger>
      <PopoverContent align="start" className="w-80 space-y-2.5">
        <AddForm {...props} />
      </PopoverContent>
    </Popover>
  );
}

function AddForm({ sessionId, traceId, reason = "manual" }: Omit<Props, "label">) {
  const [dataset, setDataset] = useState("");
  const [newName, setNewName] = useState("");
  const [why, setWhy] = useState<CaseReason>(reason);
  const [note, setNote] = useState("");
  const [added, setAdded] = useState<{ id: number; name: string; c: DatasetCase } | null>(null);
  const list = useDatasets();
  const create = useCreateDataset();
  const add = useAddCase();
  const datasets = list.data?.datasets ?? [];
  const chosen = dataset || (datasets.length ? String(datasets[0].id) : NEW);
  const creating = chosen === NEW;
  const ready = creating ? newName.trim() !== "" : true;
  const busy = create.isPending || add.isPending;
  const error = (create.error ?? add.error) as Error | null;
  const field = "h-8 w-full rounded-md border border-input bg-background px-2 text-sm";

  async function submit() {
    create.reset();
    add.reset();
    try {
      const target = creating ? await create.mutateAsync({ name: newName.trim(), description: "" }) : datasets.find((d) => String(d.id) === chosen);
      if (!target) return;
      const c = await add.mutateAsync({ dataset: target.id, session_id: sessionId, trace_id: traceId, reason: why, note: note.trim() || undefined });
      setAdded({ id: target.id, name: target.name, c });
    } catch {
      /* shown below */
    }
  }

  return added ? (
    <div className="space-y-1.5 text-sm">
      <p>Added to <Link to={`/datasets/${added.id}`} className="font-medium text-primary hover:underline">{added.name}</Link>.</p>
      <p className="text-xs text-muted-foreground">
        {added.c.turns} turn{added.c.turns === 1 ? "" : "s"}, {added.c.tool_calls} tool call{added.c.tool_calls === 1 ? "" : "s"}
        {added.c.complete ? ", complete." : " — some parts were not kept: the case says which."}
      </p>
    </div>
  ) : (
    <form className="space-y-2.5" onSubmit={(e) => { e.preventDefault(); if (ready && !busy) void submit(); }}>
      <label className="block text-xs text-muted-foreground">
        Dataset
        <select value={chosen} onChange={(e) => setDataset(e.target.value)} className={field}>
          {datasets.map((d) => <option key={d.id} value={d.id}>{d.name} ({d.cases})</option>)}
          <option value={NEW}>New dataset…</option>
        </select>
      </label>
      {creating && (
        <label className="block text-xs text-muted-foreground">
          Name
          <input value={newName} onChange={(e) => setNewName(e.target.value)} placeholder="Mail drafting" className={field} autoFocus />
        </label>
      )}
      <label className="block text-xs text-muted-foreground">
        Why
        <select value={why} onChange={(e) => setWhy(e.target.value as CaseReason)} className={field}>
          {REASONS.map((r) => <option key={r.value} value={r.value}>{r.label}</option>)}
        </select>
      </label>
      <label className="block text-xs text-muted-foreground">
        Note (optional)
        <textarea value={note} onChange={(e) => setNote(e.target.value)} rows={2} placeholder="What should a better version do?" className="w-full rounded-md border border-input bg-background px-2 py-1 text-sm" />
      </label>
      <p className="text-[11px] text-muted-foreground">{traceId && sessionId ? "Only this turn is kept." : "The whole conversation is kept."}</p>
      {error && <p className="text-xs text-destructive">{error.message}</p>}
      <Button type="submit" size="sm" disabled={!ready || busy} className="w-full">{busy ? "Adding…" : "Add"}</Button>
    </form>
  );
}
