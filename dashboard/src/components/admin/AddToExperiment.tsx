import { useState } from "react";
import { Link } from "react-router-dom";
import { FlaskConical } from "lucide-react";
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/popover";
import { Button } from "@/components/ui/button";
import { useAddToExperiment, useExperiments } from "@/lib/api/experiments";

/** Puts this conversation in an experiment as one of its variants, so it can be compared with its replays. */
export function AddToExperiment({ sessionId }: { sessionId: string }) {
  const [open, setOpen] = useState(false);
  const [experiment, setExperiment] = useState("");
  const [variant, setVariant] = useState("original");
  const [source, setSource] = useState("");
  const known = useExperiments(365);
  const add = useAddToExperiment();
  const ready = experiment.trim() !== "" && variant.trim() !== "";
  const field = "h-8 w-full rounded-md border border-input bg-background px-2 text-sm";
  return (
    <Popover open={open} onOpenChange={(o) => { setOpen(o); if (!o) add.reset(); }}>
      <PopoverTrigger asChild>
        <button type="button" className="inline-flex items-center gap-1 hover:text-foreground"><FlaskConical className="h-3.5 w-3.5" /> Add to an experiment</button>
      </PopoverTrigger>
      <PopoverContent align="start" className="w-80 space-y-2.5">
        {add.isSuccess ? (
          <p className="text-sm">
            Added to <Link to={`/experiments/${encodeURIComponent(experiment.trim())}`} className="font-medium text-primary hover:underline">{experiment.trim()}</Link> as <span className="font-mono">{variant.trim()}</span>.
          </p>
        ) : (
          <form
            className="space-y-2.5"
            onSubmit={(e) => {
              e.preventDefault();
              if (ready) add.mutate({ experiment: experiment.trim(), session_id: sessionId, variant: variant.trim(), source_session_id: source.trim() || undefined });
            }}
          >
            <label className="block text-xs text-muted-foreground">
              Experiment
              <input list="known-experiments" value={experiment} onChange={(e) => setExperiment(e.target.value)} placeholder="memory-tree" className={field} autoFocus />
              <datalist id="known-experiments">{(known.data?.experiments ?? []).map((x) => <option key={x.experiment} value={x.experiment} />)}</datalist>
            </label>
            <label className="block text-xs text-muted-foreground">
              Variant
              <input value={variant} onChange={(e) => setVariant(e.target.value)} className={field} />
            </label>
            <label className="block text-xs text-muted-foreground">
              Replay of (optional)
              <input value={source} onChange={(e) => setSource(e.target.value)} placeholder="the original conversation's id" className={`${field} font-mono text-xs`} />
            </label>
            {add.isError && <p className="text-xs text-destructive">{(add.error as Error).message}</p>}
            <Button type="submit" size="sm" disabled={!ready || add.isPending} className="w-full">{add.isPending ? "Adding…" : "Add"}</Button>
          </form>
        )}
      </PopoverContent>
    </Popover>
  );
}
