import { beforeEach, describe, expect, it, vi } from "vitest";
import { fireEvent, render, screen, within } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import Alerts from "./Alerts";

const { calls, mutation, state } = vi.hoisted(() => {
  const calls: { kind: string; arg: unknown }[] = [];
  const mutation = (kind: string, data?: unknown) => () => ({ mutate: (arg: unknown, o?: { onSuccess?: (d: unknown) => void }) => { calls.push({ kind, arg }); o?.onSuccess?.(data); }, isPending: false, error: null, data });
  const state = { overview: {} as Record<string, unknown>, tested: undefined as unknown };
  return { calls, mutation, state };
});
const channels = [
  { id: 1, name: "On-call team", kind: "telegram", target: "-100200", hint: "…OKEN", created_at: "2026-12-13T08:00:00Z" },
  { id: 2, name: "Ops hook", kind: "webhook", hint: "…path", created_at: "2026-12-13T08:00:00Z" },
];
const rules = [
  { id: 7, name: "Agent blocked", kind: "reports", threshold: 1, window_minutes: 60, channel_id: 1, repeat_minutes: 0, enabled: true, state: "firing", value: 2, checked_at: "2026-12-13T09:00:00Z", fired_at: "2026-12-13T08:59:00Z", created_at: "2026-12-13T08:00:00Z" },
  { id: 8, name: "Spend", kind: "cost", threshold: 20, window_minutes: 1440, app_id: "support", channel_id: 2, repeat_minutes: 60, enabled: true, state: "ok", value: 3.5, checked_at: "2026-12-13T09:00:00Z", created_at: "2026-12-13T08:00:00Z" },
];

vi.mock("@/lib/api/alerts", () => ({
  useAlerts: () => state.overview,
  useAlertEvents: () => ({ isLoading: false, error: null, data: { items: [{ id: 3, rule_id: 7, channel_id: 1, at: "2026-12-13T08:59:00Z", kind: "fired", value: 1, message: "[FIRING] Agent blocked: 1 problems reported by agents\n• agent report (blocking): No mailbox is connected", delivered: true }] } }),
  useAddChannel: mutation("add channel", { id: 9, name: "Phones", kind: "telegram", target: "-100300", hint: "…:abc", created_at: "2026-12-13T14:00:00Z" }),
  useDeleteChannel: mutation("delete channel"),
  useTestChannel: () => mutation("test", state.tested)(),
  useAddRule: mutation("add rule"),
  useUpdateRule: mutation("update rule"),
  useDeleteRule: mutation("delete rule"),
  useCheckRule: mutation("check"),
}));
vi.mock("@/lib/api/usage", async (orig) => ({
  ...(await orig<typeof import("@/lib/api/usage")>()),
  useUsageByApp: () => ({ data: { apps: [{ app_id: "support" }] } }),
}));

beforeEach(() => {
  calls.length = 0;
  state.tested = undefined;
  state.overview = { isLoading: false, error: null, data: { rules, channels, interval_seconds: 60, can_add_channels: true, traces_enabled: true, dashboard_linked: true } };
});

describe("Alerts", () => {
  it("shows each rule's state, condition and value, and what was sent", () => {
    render(<MemoryRouter><Alerts /></MemoryRouter>);
    const blocked = screen.getByText("Agent blocked", { selector: "td" }).closest("tr")!;
    expect(within(blocked).getByText("firing")).toBeInTheDocument();
    expect(within(blocked).getByText("1 reports or more in 1 hour")).toBeInTheDocument();
    expect(within(blocked).getByText("On-call team")).toBeInTheDocument();
    const spend = screen.getByText("Spend", { selector: "td" }).closest("tr")!;
    expect(within(spend).getByText("$20 or more in 1 day · support")).toBeInTheDocument();
    expect(within(spend).getByText("$3.50")).toBeInTheDocument();
    expect(screen.getByText("1 firing")).toBeInTheDocument();

    fireEvent.click(screen.getByRole("button", { name: /Fired/ }));
    expect(screen.getByText(/No mailbox is connected/)).toBeInTheDocument();
  });

  it("adds a rule on a channel, checks it, turns it off and edits it", () => {
    render(<MemoryRouter><Alerts /></MemoryRouter>);
    fireEvent.click(screen.getByRole("button", { name: /New rule/ }));
    const dialog = screen.getByRole("dialog");
    fireEvent.change(within(dialog).getByLabelText("Name"), { target: { value: "Tools failing" } });
    fireEvent.change(within(dialog).getByLabelText(/Threshold/), { target: { value: "3" } });
    fireEvent.change(within(dialog).getByLabelText(/Over the last/), { target: { value: "10" } });
    fireEvent.change(within(dialog).getByLabelText("Tell"), { target: { value: "2" } });
    fireEvent.click(within(dialog).getByRole("button", { name: "Add rule" }));
    expect(calls).toContainEqual({ kind: "add rule", arg: { name: "Tools failing", kind: "failures", threshold: 3, window_minutes: 10, channel_id: 2, repeat_minutes: 0, app_id: "" } });

    fireEvent.click(screen.getByRole("button", { name: "Check Spend now" }));
    fireEvent.click(screen.getByRole("switch", { name: "Rule Spend on" }));
    expect(calls).toContainEqual({ kind: "check", arg: 8 });
    expect(calls).toContainEqual({ kind: "update rule", arg: { id: 8, enabled: false } });

    fireEvent.click(screen.getByRole("button", { name: "Edit Spend" }));
    const edit = screen.getByRole("dialog");
    expect(within(edit).getByLabelText(/Only this app/)).toHaveValue("support");
    fireEvent.change(within(edit).getByLabelText(/Threshold/), { target: { value: "50" } });
    fireEvent.click(within(edit).getByRole("button", { name: "Save" }));
    expect(calls).toContainEqual({ kind: "update rule", arg: expect.objectContaining({ id: 8, threshold: 50, app_id: "support", channel_id: 2 }) });
  });

  it("adds a Telegram channel with its chat id and keeps a used channel from being deleted", () => {
    render(<MemoryRouter><Alerts /></MemoryRouter>);
    expect(screen.getByRole("button", { name: "Delete channel On-call team" })).toBeDisabled();
    fireEvent.click(screen.getByRole("button", { name: /Add channel/ }));
    const dialog = screen.getByRole("dialog");
    fireEvent.click(within(dialog).getByRole("radio", { name: "Telegram" }));
    fireEvent.change(within(dialog).getByLabelText("Name"), { target: { value: "Phones" } });
    fireEvent.change(within(dialog).getByLabelText("Bot token"), { target: { value: "42:abc" } });
    fireEvent.change(within(dialog).getByLabelText("Chat id"), { target: { value: "-100300" } });
    fireEvent.click(within(dialog).getByRole("button", { name: "Add channel" }));
    expect(calls).toContainEqual({ kind: "add channel", arg: { name: "Phones", kind: "telegram", secret: "42:abc", target: "-100300" } });
  });

  it("asks for a channel first when New rule is pressed with none, then opens the rule on it", () => {
    state.overview = { isLoading: false, error: null, data: { rules: [], channels: [], interval_seconds: 60, can_add_channels: true, traces_enabled: true, dashboard_linked: true } };
    render(<MemoryRouter><Alerts /></MemoryRouter>);
    const newRule = screen.getByRole("button", { name: /New rule/ });
    expect(newRule).toBeEnabled();
    fireEvent.click(newRule);
    const channel = screen.getByRole("dialog");
    expect(within(channel).getByText(/add the channel first; the rule opens next/)).toBeInTheDocument();
    fireEvent.click(within(channel).getByRole("radio", { name: "Telegram" }));
    fireEvent.change(within(channel).getByLabelText("Name"), { target: { value: "Phones" } });
    fireEvent.change(within(channel).getByLabelText("Bot token"), { target: { value: "42:abc" } });
    fireEvent.change(within(channel).getByLabelText("Chat id"), { target: { value: "-100300" } });
    fireEvent.click(within(channel).getByRole("button", { name: "Add channel" }));
    const rule = screen.getByRole("dialog");
    expect(within(rule).getByText("New alert rule")).toBeInTheDocument();
    fireEvent.change(within(rule).getByLabelText("Name"), { target: { value: "Agent blocked" } });
    fireEvent.click(within(rule).getByRole("button", { name: "Add rule" }));
    expect(calls).toContainEqual({ kind: "add rule", arg: expect.objectContaining({ name: "Agent blocked", channel_id: 9 }) });
  });

  it("says why a test did not arrive", () => {
    state.tested = { delivered: false, error: "the channel answered 400: chat not found" };
    render(<MemoryRouter><Alerts /></MemoryRouter>);
    expect(screen.getAllByText(/Not delivered: the channel answered 400: chat not found/).length).toBeGreaterThan(0);
  });

  it("says what to set when the gateway cannot check rules or store channels", () => {
    state.overview = { isLoading: false, error: null, data: { rules: [], channels: [], interval_seconds: 0, can_add_channels: false, traces_enabled: false, dashboard_linked: false } };
    render(<MemoryRouter><Alerts /></MemoryRouter>);
    expect(screen.getByText(/TIDE_GATEWAY_ALERTS_INTERVAL_S is 0/)).toBeInTheDocument();
    expect(screen.getByText(/Traces are off on this gateway/)).toBeInTheDocument();
    expect(screen.getAllByText(/TIDE_GATEWAY_MASTER_KEY/).length).toBeGreaterThan(0);
    expect(screen.getByRole("button", { name: /Add channel/ })).toBeDisabled();
    expect(screen.getByRole("button", { name: /New rule/ })).toBeDisabled();
  });
});
