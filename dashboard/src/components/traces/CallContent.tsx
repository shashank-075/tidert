import { useState } from "react";
import { Check, Copy } from "lucide-react";
import { GatewayApiError } from "@/lib/api/client";
import { useCallContent } from "@/lib/api/traces";
import { cn } from "@/lib/utils";
import { readInput, readOutput, type Message } from "@/lib/traces/content";

const ROLE: Record<string, string> = { system: "Instructions", user: "User", assistant: "Agent", tool: "Tool result" };

function Bubble({ m }: { m: Message }) {
  const limit = m.role === "system" || m.role === "tool" ? 220 : 600;
  const [all, setAll] = useState(false);
  const long = m.text.length > limit;
  return (
    <li className={cn("rounded-lg px-3 py-2", m.role === "user" ? "bg-muted/70" : m.role === "assistant" ? "border border-border" : "bg-muted/30")}>
      <div className="mb-0.5 text-xs font-medium text-muted-foreground">{ROLE[m.role] ?? m.role}</div>
      {m.text && <p className={cn("whitespace-pre-wrap break-words leading-5", m.role === "tool" ? "font-mono text-xs" : "text-[13px]")}>{long && !all ? `${m.text.slice(0, limit)}…` : m.text}</p>}
      {long && <button type="button" onClick={() => setAll((a) => !a)} className="mt-1 text-xs text-primary hover:underline">{all ? "Show less" : "Show all"}</button>}
      {m.calls?.map((c, i) => <div key={i} className="mt-1.5 rounded-md bg-muted/60 px-2 py-1 font-mono text-xs"><span className="font-semibold">{c.name.replace(/__/g, ".")}</span><span className="break-all text-muted-foreground">{c.args}</span></div>)}
    </li>
  );
}

/** What a model call received and answered, read from the gateway only when the card asks for it. */
export function CallContent({ traceId, spanId, defaultOpen = false }: { traceId: string; spanId: string; defaultOpen?: boolean }) {
  const [open, setOpen] = useState(defaultOpen);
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
      <div className="flex items-center justify-between text-xs text-muted-foreground">
        <span>Received{input ? ` · ${input.messages.length} messages${input.tools ? ` · ${input.tools} tools offered` : ""}` : ""}</span>
        <button type="button" onClick={() => copy("in", q.data!.input)} className="inline-flex items-center gap-1 hover:text-foreground">{copied === "in" ? <Check className="h-3 w-3" /> : <Copy className="h-3 w-3" />} request</button>
      </div>
      {input ? <ol className="space-y-1.5">{input.messages.map((m, i) => <Bubble key={i} m={m} />)}</ol> : <pre className="max-h-72 overflow-auto whitespace-pre-wrap break-all rounded-md bg-muted/60 p-2 font-mono text-xs">{q.data.input}</pre>}
      <div className="flex items-center justify-between text-xs text-muted-foreground">
        <span>Answered</span>
        <button type="button" onClick={() => copy("out", q.data!.output)} className="inline-flex items-center gap-1 hover:text-foreground">{copied === "out" ? <Check className="h-3 w-3" /> : <Copy className="h-3 w-3" />} answer</button>
      </div>
      <ol className="space-y-1.5">{output.map((m, i) => <Bubble key={i} m={m} />)}</ol>
      {q.data.truncated && <p className="text-xs text-warning">Cut at the gateway's limit (TIDE_GATEWAY_TRACES_CONTENT_MAX_BYTES).</p>}
    </div>
  );
}
