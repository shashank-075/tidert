import { describe, expect, it, vi } from "vitest";
import { fireEvent, render, screen, within } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { FailuresView } from "./FailuresView";

const now = Date.now() * 1e6;
const cause = (step: string, kind: string, code: string, message: string, count: number, users: number) => ({
  kind, step, code, message, count, traces: count, sessions: 2, users, first_ns: now - 3e12, last_ns: now - 6e10,
  per_day: { [new Date().toISOString().slice(0, 10)]: count }, recent_traces: [`t-${step}`],
});

vi.mock("@/lib/api/traces", () => ({
  useTraceFailures: () => ({
    isLoading: false,
    error: null,
    data: {
      complete: true,
      spans: 30,
      causes: [
        cause("mcp.gmail_create_draft", "tool", "invalid_input", "Write this mail in English", 23, 3),
        cause("claude-sonnet", "model", "upstream_error: rate_limit", "Rate limit reached", 4, 1),
        cause("mcp.find_deal", "tool", "", "no reason recorded", 3, 2),
        { ...cause("mcp.gmail_create_draft", "reported", "blocking", "The draft tool refuses every mail to this promoter", 2, 1), tried: "Answer the Lyon offer", blocker: "Write this mail in English", needs: "The contact's language", reporter: "context_builder__report_problem" },
      ],
    },
  }),
}));

describe("Failures", () => {
  it("groups failures by cause, sorts them and links to their traces", () => {
    render(<MemoryRouter><FailuresView hours={168} /></MemoryRouter>);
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
    render(<MemoryRouter><FailuresView hours={168} /></MemoryRouter>);
    expect(screen.getByText("30", { selector: "span" }).parentElement).toHaveTextContent("30 failed steps · 2 problems reported by agents");
    fireEvent.click(screen.getByRole("tab", { name: "Reported by the agent" }));
    const rows = screen.getAllByRole("row").slice(1);
    expect(rows).toHaveLength(1);
    expect(within(rows[0]).getByText("blocking")).toBeInTheDocument();
    expect(rows[0]).toHaveTextContent("The draft tool refuses every mail to this promoter");
    expect(rows[0]).toHaveTextContent("Trying to Answer the Lyon offer");
    expect(rows[0]).toHaveTextContent("Blocked by Write this mail in English");
    expect(rows[0]).toHaveTextContent("Needs The contact's language");
    const all = within(rows[0]).getByRole("link", { name: "All traces" }).getAttribute("href")!;
    expect(new URLSearchParams(all.split("?")[1]).get("tool")).toBe("context_builder__report_problem");
    expect(new URLSearchParams(all.split("?")[1]).get("error")).toBeNull();
  });
});
