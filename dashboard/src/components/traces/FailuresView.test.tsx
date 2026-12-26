import { describe, expect, it, vi } from "vitest";
import { fireEvent, render, screen, within } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { FailuresView } from "./FailuresView";
import { periodOf } from "@/lib/period";

const PERIOD = periodOf(new URLSearchParams("period=7d"), "7d", new Date());

const now = Date.now() * 1e6;
const cause = (step: string, kind: string, code: string, message: string, count: number, users: number) => ({
  kind, step, code, message, count, traces: count, sessions: 2, users, first_ns: now - 3e12, last_ns: now - 6e10,
  per_day: { [new Date().toISOString().slice(0, 10)]: count }, recent_traces: [`t-${step}`], status: "open",
});
const stateSaved = vi.fn();

const occurrencesAsked = vi.fn();
const occurrence = (n: number, over: Record<string, unknown> = {}) => ({
  trace_id: `${n}`.repeat(32).slice(0, 32), span_id: `${n}`.repeat(16).slice(0, 16), start_ns: now - n * 6e10, duration_ms: 700,
  error: 'tool=mcp.gmail_create_draft: {"status":"error","error":{"code":"invalid_input","message":"Write this mail in English"}}',
  user_id: "u-ada", app_id: "support", session_id: "conv-1::mail_writer#7", conversation: "conv-1", agent: "mail_writer", sub_agent: true,
  model: "anthropic/claude-haiku-5.5", call_id: "call-1", request_span_id: "a".repeat(16), next_span_id: "b".repeat(16), ...over,
});
const asked = JSON.stringify({ to: "lena@club.de", subject: "Offre du 14 mars" });
let contentKept = true;

vi.mock("@/lib/api/auth", () => ({ useUserDirectory: () => ({ data: new Map([["u-ada", { email: "ada@acme.test" }]]) }) }));

vi.mock("@/lib/api/traces", () => ({
  useSetFailureState: () => ({ mutate: stateSaved, isPending: false, error: null }),
  useFailureOccurrences: (_c: unknown, _h: number, opts: { user?: string; before?: string }) => {
    occurrencesAsked(opts);
    const items = opts.before ? [occurrence(3, { user_id: "u-bob", conversation: "conv-2", session_id: "conv-2", sub_agent: false, agent: "assistant" })] : [occurrence(1), occurrence(2)];
    return { isLoading: false, isFetching: false, error: null, data: { items: opts.user === "u-bob" ? items.slice(0, 0) : items, next_before: opts.before ? undefined : "123", content_kept: contentKept } };
  },
  useCallContent: (_t: string, span: string, enabled: boolean) => {
    if (!enabled) return { isLoading: false, data: undefined, error: null };
    if (span === "a".repeat(16)) return { isLoading: false, error: null, data: { output: JSON.stringify([{ message: { role: "assistant", tool_calls: [{ id: "call-1", function: { name: "context_builder__execute_tool", arguments: JSON.stringify({ name: "mcp__gmail_create_draft", params: asked }) } }] } }]) } };
    return { isLoading: false, error: null, data: { input: JSON.stringify({ messages: [{ role: "tool", tool_call_id: "call-1", content: "Write this mail in English: no thread or saved language is known" }] }) } };
  },
  useTraceFailures: () => ({
    isLoading: false,
    error: null,
    data: {
      complete: true,
      spans: 30,
      summary: { open: 3, regressed: 1, watching: 0, verified: 1, archived: 1, avoided: 10 },
      causes: [
        cause("mcp.gmail_create_draft", "tool", "invalid_input", "Write this mail in English", 23, 3),
        { ...cause("claude-sonnet", "model", "upstream_error: rate_limit", "Rate limit reached", 4, 1), status: "regressed", status_by: "paul", status_ns: now - 2e12, status_note: "raised the limit", since_status: 2 },
        { ...cause("mcp.update_contract", "tool", "", "Contract field rejected", 5, 1), status: "resolved", status_by: "paul", status_ns: now - 1e12, status_note: "fixed by #2132",
          status_fix: "https://github.com/acme/app/pull/2132", verified: true, rate_before: 2.5, rate_after: 0, avoided: 10, since_status: 0,
          history: [{ status: "resolved", note: "fixed by #2132", fix: "https://github.com/acme/app/pull/2132", changed_by: "paul", changed_ns: now - 1e12 }] },
        { ...cause("mcp.fetch_thread", "tool", "not_found", "Thread gone", 1, 1), status: "archived", status_by: "paul", status_ns: now - 1e12 },
        cause("mcp.find_deal", "tool", "", "no reason recorded", 3, 2),
        { ...cause("mcp.gmail_create_draft", "reported", "blocking", "The draft tool refuses every mail to this promoter", 2, 1), tried: "Answer the Lyon offer", blocker: "Write this mail in English", needs: "The contact's language", reporter: "context_builder__report_problem" },
      ],
    },
  }),
}));

describe("Failures", () => {
  it("groups failures by cause, sorts them and links to their traces", () => {
    render(<MemoryRouter><FailuresView period={PERIOD} /></MemoryRouter>);
    expect(screen.getByText("30")).toBeInTheDocument();
    fireEvent.click(screen.getByRole("tab", { name: "Failures" }));
    const rows = screen.getAllByRole("row").slice(1);
    expect(within(rows[0]).getByText("Write this mail in English")).toBeInTheDocument();
    expect(within(rows[0]).getByRole("link", { name: "Latest" })).toHaveAttribute("href", "/traces/t-mcp.gmail_create_draft");
    const all = within(rows[0]).getByRole("link", { name: "All traces" }).getAttribute("href")!;
    expect(new URLSearchParams(all.split("?")[1]).get("tool")).toBe("mcp.gmail_create_draft");
    expect(new URLSearchParams(all.split("?")[1]).get("error")).toBe("Write this mail in English");
    fireEvent.click(screen.getByRole("button", { name: "Users" }));
    expect(within(screen.getAllByRole("row")[1]).getByText("Write this mail in English")).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "Users" }));
    expect(within(screen.getAllByRole("row")[1]).getByText("Rate limit reached")).toBeInTheDocument();
  });
});

describe("Each failure of a cause", () => {
  it("says who, which conversation and agent, what the agent sent and what came back, and opens the exact step", () => {
    contentKept = true;
    render(<MemoryRouter><FailuresView period={PERIOD} /></MemoryRouter>);
    fireEvent.click(screen.getAllByText("Write this mail in English").find((e) => !e.closest("tr")?.textContent?.includes("Blocked by"))!);
    const list = screen.getByLabelText("Failures of mcp.gmail_create_draft");
    const rows = within(list).getAllByRole("row").slice(1);
    expect(rows).toHaveLength(2);
    expect(within(rows[0]).getByText("ada@acme.test")).toBeInTheDocument();
    expect(within(rows[0]).getByText("conv-1")).toBeInTheDocument();
    expect(within(rows[0]).getByText("sub-agent")).toBeInTheDocument();
    expect(within(rows[0]).getByText("anthropic/claude-haiku-5.5")).toBeInTheDocument();
    expect(within(rows[0]).getByText('to: "lena@club.de", subject: "Offre du 14 mars"')).toBeInTheDocument();
    expect(within(rows[0]).getByRole("link", { name: "Open step" })).toHaveAttribute("href", `/traces/${"1".repeat(32)}?step=${"1".repeat(16)}`);

    fireEvent.click(within(rows[0]).getByRole("button", { name: "Show this failure" }));
    expect(within(list).getByText(/"to": "lena@club.de"/)).toBeInTheDocument();
    expect(within(list).getByText("Write this mail in English: no thread or saved language is known")).toBeInTheDocument();
    expect(within(list).getByText("conv-1::mail_writer#7")).toBeInTheDocument();
    expect(within(list).getByRole("link", { name: "Open the conversation" })).toHaveAttribute("href", "/sessions/conv-1");

    fireEvent.click(within(list).getByRole("button", { name: "Next →" }));
    expect(occurrencesAsked).toHaveBeenLastCalledWith(expect.objectContaining({ before: "123" }));
    expect(within(list).getAllByRole("row").slice(1)).toHaveLength(1);
    fireEvent.click(within(list).getByRole("button", { name: "← Previous" }));
    fireEvent.click(within(within(list).getAllByRole("row")[1]).getByRole("button", { name: "Only this user" }));
    expect(occurrencesAsked).toHaveBeenLastCalledWith(expect.objectContaining({ user: "u-ada", before: undefined }));
    expect(within(list).getByRole("button", { name: /User ada@acme.test/ })).toBeInTheDocument();
  });

  it("says why the arguments are missing when the gateway keeps no content", () => {
    contentKept = false;
    render(<MemoryRouter><FailuresView period={PERIOD} /></MemoryRouter>);
    fireEvent.click(screen.getAllByText("Write this mail in English").find((e) => !e.closest("tr")?.textContent?.includes("Blocked by"))!);
    const list = screen.getByLabelText("Failures of mcp.gmail_create_draft");
    fireEvent.click(within(list).getAllByRole("button", { name: "Show this failure" })[0]);
    expect(within(list).getByText(/does not keep what model calls receive and answer/)).toBeInTheDocument();
  });
});

describe("Failures that do not load", () => {
  it("say the gateway is too old when it has no failures list, and pass on any other reason", async () => {
    const { whyNoFailures } = await import("./FailuresView");
    const { GatewayApiError } = await import("@/lib/api/client");
    expect(whyNoFailures(new GatewayApiError(400, null, "bad_request: a trace id is 32 hexadecimal characters"))).toMatch(/does not list failures yet/);
    expect(whyNoFailures(new GatewayApiError(404, null, "not found"))).toMatch(/does not list failures yet/);
    expect(whyNoFailures(new GatewayApiError(500, null, "query_failed: could not list the failures"))).toBe("query_failed: could not list the failures");
  });
});

describe("Problems the agents report", () => {
  it("sit with the failures, can be shown alone and say what the agent tried, what blocked it and what it needs", () => {
    render(<MemoryRouter><FailuresView period={PERIOD} /></MemoryRouter>);
    expect(screen.getByText("30", { selector: "span" }).parentElement).toHaveTextContent("30 failed steps · 2 problems reported by agents");
    fireEvent.click(screen.getByRole("tab", { name: "Reported by the agent" }));
    const rows = screen.getAllByRole("row").slice(1);
    expect(rows).toHaveLength(1);
    expect(within(rows[0]).getByText("blocking")).toBeInTheDocument();
    expect(rows[0]).toHaveTextContent("The draft tool refuses every mail to this promoter");
    expect(rows[0]).not.toHaveTextContent("Trying to");
    const all = within(rows[0]).getByRole("link", { name: "All traces" }).getAttribute("href")!;
    expect(new URLSearchParams(all.split("?")[1]).get("tool")).toBe("context_builder__report_problem");
    expect(new URLSearchParams(all.split("?")[1]).get("error")).toBeNull();
    fireEvent.click(screen.getByText("The draft tool refuses every mail to this promoter"));
    expect(screen.getByText("Trying to").parentElement).toHaveTextContent("Trying to Answer the Lyon offer");
    expect(screen.getByText("Blocked by").parentElement).toHaveTextContent("Blocked by Write this mail in English");
    expect(screen.getByText("Needs").parentElement).toHaveTextContent("Needs The contact's language");
  });
});

describe("The status of a cause", () => {
  it("shows when each cause first and last failed, keeps resolved and archived causes apart, flags a resolved cause that fails again, and saves a decision", () => {
    stateSaved.mockClear();
    render(<MemoryRouter><FailuresView period={PERIOD} /></MemoryRouter>);
    expect(screen.getByRole("tab", { name: /Open/ })).toHaveTextContent("Open 4");
    expect(screen.queryByText("Contract field rejected")).not.toBeInTheDocument();
    expect(screen.queryByText("Thread gone")).not.toBeInTheDocument();
    expect(screen.getByText(/1 resolved cause fails again/)).toBeInTheDocument();

    const regressed = screen.getByText("Rate limit reached").closest("tr")!;
    expect(within(regressed).getByText("Regressed")).toBeInTheDocument();
    expect(within(regressed).getByText("+2")).toBeInTheDocument();
    const firstSeen = new Date((now - 3e12) / 1e6).toLocaleString(undefined, { day: "2-digit", month: "short", hour: "2-digit", minute: "2-digit", second: "2-digit" });
    expect(within(regressed).getByTitle(firstSeen)).toBeInTheDocument();

    fireEvent.click(screen.getByText("Rate limit reached"));
    expect(screen.getByText(/raised the limit/)).toBeInTheDocument();
    expect(screen.getByText(/more times since/)).toBeInTheDocument();
    fireEvent.change(screen.getByLabelText("Resolution note"), { target: { value: "moved to the second key" } });
    fireEvent.change(screen.getByLabelText("Fix link"), { target: { value: "https://github.com/acme/app/pull/2140" } });
    fireEvent.click(screen.getByRole("button", { name: /Mark resolved/ }));
    expect(stateSaved).toHaveBeenLastCalledWith(
      { kind: "model", step: "claude-sonnet", code: "upstream_error: rate_limit", message: "Rate limit reached", status: "resolved", note: "moved to the second key", fix: "https://github.com/acme/app/pull/2140" },
      expect.anything(),
    );

    fireEvent.click(screen.getByRole("tab", { name: /Resolved/ }));
    expect(screen.queryByText("Rate limit reached")).not.toBeInTheDocument();
    fireEvent.click(screen.getByText("Contract field rejected"));
    expect(screen.getAllByText(/fixed by #2132/).length).toBeGreaterThan(0);
    fireEvent.click(screen.getByRole("button", { name: /Reopen/ }));
    expect(stateSaved).toHaveBeenLastCalledWith({ kind: "tool", step: "mcp.update_contract", code: "", message: "Contract field rejected", status: "open" });

    fireEvent.click(screen.getByRole("tab", { name: /Archived/ }));
    expect(screen.getByText("Thread gone")).toBeInTheDocument();
  });

  it("shows where the team stands, and whether a fix holds: its link, the rate before and after, the failures avoided, and its history", () => {
    render(<MemoryRouter><FailuresView period={PERIOD} /></MemoryRouter>);
    expect(screen.getByRole("button", { name: /Verified fixes 1/ })).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: /Failures avoided 10/ }));
    const row = screen.getByText("Contract field rejected").closest("tr")!;
    expect(within(row).getByText("Fix verified")).toBeInTheDocument();
    fireEvent.click(screen.getByText("Contract field rejected"));
    expect(screen.getByText("Before the fix").nextElementSibling).toHaveTextContent("2.5a day");
    expect(screen.getByText("The fix holds")).toBeInTheDocument();
    expect(screen.getByText("History")).toBeInTheDocument();
    expect(screen.getAllByRole("link", { name: "acme/app#2132" })[0]).toHaveAttribute("href", "https://github.com/acme/app/pull/2132");
  });
});
