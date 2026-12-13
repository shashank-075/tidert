import { useState } from "react";
import { Check, Copy } from "lucide-react";
import { GatewayApiError } from "@/lib/api/client";
import { useCallContent } from "@/lib/api/traces";
import { cn } from "@/lib/utils";
import { readInput, readOutput, type Message } from "@/lib/traces/content";

const ROLE: Record<string, string> = { system: "text-violet-400", user: "text-sky-400", assistant: "text-emerald-400", tool: "text-amber-400" };

function Bubble({ m }: { m: Message }) {
  const [all, setAll] = useState(false);
  const long = m.text.length > 600;
  return (
    <li className="rounded-md border border-border bg-background/50 px-2.5 py-2">
      <div className={cn("mb-1 font-mono text-[10px] uppercase tracking-wider", ROLE[m.role] ?? "text-muted-foreground")}>{m.role}</div>
      {m.text && <p className="whitespace-pre-wrap break-words text-[12.5px] leading-5">{long && !all ? `${m.text.slice(0, 600)}…` : m.text}</p>}
      {long && <button type="button" onClick={() => setAll((a) => !a)} className="mt-1 text-[11px] text-primary hover:underline">{all ? "Show less" : `Show all (${m.text.length.toLocaleString()} characters)`}</button>}
      {m.tools?.map((t, i) => <pre key={i} className="mt-1 whitespace-pre-wrap break-all rounded bg-muted/60 px-1.5 py-1 font-mono text-[11px]">{t}</pre>)}
    </li>
  );
}

/** What a model call received and answered, read from the gateway only when the card asks for it. */
export function CallContent({ traceId, spanId }: { traceId: string; spanId: string }) {
  const [open, setOpen] = useState(false);
  const [copied, setCopied] = useState("");
  const q = useCallContent(traceId, spanId, open);
  const off = q.error instanceof GatewayApiError && q.error.status === 404;
  if (!open) {
    return <button type="button" onClick={() => setOpen(true)} className="text-[12.5px] text-primary hover:underline">Show what the model received and answered</button>;
  }
  if (q.isLoading) return <p className="text-[12.5px] text-muted-foreground">Loading…</p>;
  if (off) return <p className="text-[12.5px] italic text-muted-foreground">Not kept: this gateway does not store what model calls receive and answer (TIDE_GATEWAY_TRACES_CONTENT), or the call is past the retention.</p>;
  if (q.error || !q.data) return <p className="text-[12.5px] text-destructive">Could not load the content.</p>;
  const input = readInput(q.data.input);
  const output = readOutput(q.data.output);
  const copy = (key: string, text: string) => void navigator.clipboard?.writeText(text).then(() => { setCopied(key); setTimeout(() => setCopied(""), 1400); });
  return (
    <div className="space-y-2">
      <div className="flex items-center justify-between text-[11.5px] text-muted-foreground">
        <span>Received{input ? ` · ${input.messages.length} messages${input.tools ? ` · ${input.tools} tools offered` : ""}` : ""}</span>
        <button type="button" onClick={() => copy("in", q.data!.input)} className="inline-flex items-center gap-1 hover:text-foreground">{copied === "in" ? <Check className="h-3 w-3" /> : <Copy className="h-3 w-3" />} request</button>
      </div>
      {input ? <ol className="max-h-72 space-y-1.5 overflow-y-auto pr-1">{input.messages.map((m, i) => <Bubble key={i} m={m} />)}</ol> : <pre className="max-h-72 overflow-auto whitespace-pre-wrap break-all rounded bg-muted/60 p-2 font-mono text-[11px]">{q.data.input}</pre>}
      <div className="flex items-center justify-between text-[11.5px] text-muted-foreground">
        <span>Answered</span>
        <button type="button" onClick={() => copy("out", q.data!.output)} className="inline-flex items-center gap-1 hover:text-foreground">{copied === "out" ? <Check className="h-3 w-3" /> : <Copy className="h-3 w-3" />} answer</button>
      </div>
      <ol className="space-y-1.5">{output.map((m, i) => <Bubble key={i} m={m} />)}</ol>
      {q.data.truncated && <p className="text-[11px] text-amber-400">Cut at the gateway's limit (TIDE_GATEWAY_TRACES_CONTENT_MAX_BYTES).</p>}
    </div>
  );
}
