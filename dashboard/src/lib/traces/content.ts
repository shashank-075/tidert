export type Message = { role: string; text: string; tools?: string[] };

function textOf(content: unknown): string {
  if (typeof content === "string") return content;
  if (Array.isArray(content)) return content.map((p) => (typeof p === "string" ? p : typeof p?.text === "string" ? p.text : p?.type ? `[${p.type}]` : "")).filter(Boolean).join("\n");
  return content == null ? "" : JSON.stringify(content);
}

export function readInput(raw: string): { messages: Message[]; tools: number } | null {
  try {
    const body = JSON.parse(raw);
    const msgs: Message[] = (body?.messages ?? []).map((m: { role?: string; content?: unknown; tool_calls?: { function?: { name?: string; arguments?: string } }[] }) => ({
      role: m.role ?? "?",
      text: textOf(m.content),
      tools: m.tool_calls?.map((c) => `${c.function?.name ?? "tool"}(${c.function?.arguments ?? ""})`),
    }));
    return { messages: msgs, tools: Array.isArray(body?.tools) ? body.tools.length : 0 };
  } catch {
    return null;
  }
}

export function readOutput(raw: string): Message[] {
  try {
    const v = JSON.parse(raw);
    if (Array.isArray(v)) {
      return v.map((c: { message?: { role?: string; content?: unknown; tool_calls?: { function?: { name?: string; arguments?: string } }[] } }) => ({
        role: c.message?.role ?? "assistant",
        text: textOf(c.message?.content),
        tools: c.message?.tool_calls?.map((t) => `${t.function?.name ?? "tool"}(${t.function?.arguments ?? ""})`),
      }));
    }
  } catch {
    return [{ role: "assistant", text: raw }];
  }
  return [{ role: "assistant", text: raw }];
}
