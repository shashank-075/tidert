export type ToolCall = { id: string; name: string; args: string };
export type Message = { role: string; text: string; tools?: string[]; calls?: ToolCall[]; toolCallId?: string };

type RawCall = { id?: string; function?: { name?: string; arguments?: string } };
type RawMessage = { role?: string; content?: unknown; tool_calls?: RawCall[]; tool_call_id?: string };

function textOf(content: unknown): string {
  if (typeof content === "string") return content;
  if (Array.isArray(content)) return content.map((p) => (typeof p === "string" ? p : typeof p?.text === "string" ? p.text : p?.type ? `[${p.type}]` : "")).filter(Boolean).join("\n");
  return content == null ? "" : JSON.stringify(content);
}

function message(m: RawMessage, fallbackRole: string): Message {
  const calls = (m.tool_calls ?? []).map((c) => ({ id: c.id ?? "", name: c.function?.name ?? "tool", args: c.function?.arguments ?? "" }));
  return {
    role: m.role ?? fallbackRole,
    text: textOf(m.content),
    calls: calls.length ? calls : undefined,
    tools: calls.length ? calls.map((c) => `${c.name}(${c.args})`) : undefined,
    toolCallId: m.tool_call_id,
  };
}

export function readInput(raw: string): { messages: Message[]; tools: number } | null {
  try {
    const body = JSON.parse(raw);
    return { messages: (body?.messages ?? []).map((m: RawMessage) => message(m, "?")), tools: Array.isArray(body?.tools) ? body.tools.length : 0 };
  } catch {
    return null;
  }
}

export function readOutput(raw: string): Message[] {
  try {
    const v = JSON.parse(raw);
    if (Array.isArray(v)) return v.map((c: { message?: RawMessage }) => message(c.message ?? {}, "assistant"));
  } catch {
    return [{ role: "assistant", text: raw }];
  }
  return [{ role: "assistant", text: raw }];
}

export type Change = { kind: "added" | "changed" | "removed"; index: number; role: string; before: number; after: number; text: string };

/** What changed in the messages a model received between two calls of the same agent. */
export function diffMessages(before: Message[], after: Message[]): { kept: number; changes: Change[] } {
  const size = (m: Message) => m.text.length + (m.tools ?? []).join("").length;
  const changes: Change[] = [];
  let kept = 0;
  const n = Math.min(before.length, after.length);
  for (let i = 0; i < n; i++) {
    if (before[i].role === after[i].role && before[i].text === after[i].text && (before[i].tools ?? []).join() === (after[i].tools ?? []).join()) {
      kept++;
      continue;
    }
    changes.push({ kind: "changed", index: i, role: after[i].role, before: size(before[i]), after: size(after[i]), text: after[i].text });
  }
  for (let i = n; i < after.length; i++) changes.push({ kind: "added", index: i, role: after[i].role, before: 0, after: size(after[i]), text: after[i].text || (after[i].tools ?? []).join("\n") });
  for (let i = n; i < before.length; i++) changes.push({ kind: "removed", index: i, role: before[i].role, before: size(before[i]), after: 0, text: before[i].text });
  return { kept, changes };
}

/** The model's request for a tool call and the result it then received, matched by the call's id or, failing that, its name. */
export function toolExchange(requestOutput: Message[], nextInput: Message[] | null, callId: string, name: string): { args?: string; result?: string } {
  const calls = requestOutput.flatMap((m) => m.calls ?? []);
  const call = calls.find((c) => callId && c.id === callId) ?? calls.find((c) => sameTool(c.name, name)) ?? calls.find((c) => sameTool(wrapped(c.args)?.name ?? "", name));
  const id = call?.id || callId;
  const res = (nextInput ?? []).find((m) => m.role === "tool" && id && m.toolCallId === id);
  const inner = call && !sameTool(call.name, name) ? wrapped(call.args) : undefined;
  return { args: inner && sameTool(inner.name, name) ? inner.params : call?.args, result: res?.text };
}

const toolKey = (n: string) => n.replace(/__/g, ".").toLowerCase();

function sameTool(a: string, b: string): boolean {
  if (!a || !b) return false;
  const x = toolKey(a), y = toolKey(b);
  return x === y || x.endsWith(`.${y}`) || y.endsWith(`.${x}`) || x.endsWith(`_${y.split(".").pop()}`) || y.endsWith(`_${x.split(".").pop()}`);
}

/** A call made through a tool that runs another tool ({name, params}): the tool it ran and its arguments. */
function wrapped(args: string): { name: string; params: string } | undefined {
  try {
    const v = JSON.parse(args);
    if (v && typeof v.name === "string" && v.params !== undefined) return { name: v.name, params: typeof v.params === "string" ? v.params : JSON.stringify(v.params) };
  } catch {
    return undefined;
  }
  return undefined;
}

/** The arguments as one line: `to: "lena@…", subject: "…"`. */
export function argsPreview(raw: string): string {
  try {
    const v = JSON.parse(raw);
    if (v && typeof v === "object" && !Array.isArray(v)) return Object.entries(v).map(([k, x]) => `${k}: ${JSON.stringify(x)}`).join(", ");
  } catch {
    return raw;
  }
  return raw;
}
