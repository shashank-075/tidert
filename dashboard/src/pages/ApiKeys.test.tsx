import { beforeAll, describe, expect, it, vi } from "vitest";
import { fireEvent, render, screen, within } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import ApiKeys from "./ApiKeys";
import { GatewayApiError } from "@/lib/api/client";
import { AppSidebar } from "@/components/admin/AppSidebar";
import { SidebarProvider } from "@/components/ui/sidebar";

const mine = [{ id: "k1", prefix: "sk-tide-mine", name: "ci-runner", scopes: ["chat:write"], last_used_at: null, expires_at: null, created_at: "2026-12-01T00:00:00Z", revoked_at: null }];
const everyone = [
  { ...mine[0], user_id: "u1", total_calls: 3, total_tokens: 120, total_cost_usd: 0.02 },
  { id: "k2", prefix: "sk-tide-other", name: "billing-sync", scopes: ["chat:write"], last_used_at: null, expires_at: null, created_at: "2026-12-02T00:00:00Z", revoked_at: null, user_id: "u2", total_calls: 9, total_tokens: 900, total_cost_usd: 0.4 },
];

const alerts = vi.hoisted(() => ({ rules: [] as { enabled: boolean; state: string }[] }));
const yours = vi.hoisted(() => ({ state: null as null | { data: unknown; isLoading: boolean; error: unknown } }));
vi.mock("@/lib/api/alerts", async (orig) => ({
  ...(await orig<typeof import("@/lib/api/alerts")>()),
  useAlerts: () => ({ data: { rules: alerts.rules } }),
}));

vi.mock("@/lib/api/apiKeys", async (orig) => ({
  ...(await orig<typeof import("@/lib/api/apiKeys")>()),
  useApiKeys: () => yours.state ?? { data: mine, isLoading: false, error: null },
  useAdminApiKeys: () => ({ data: everyone, isLoading: false, error: null, refetch: vi.fn() }),
  useAdminRevokeApiKey: () => ({ mutateAsync: vi.fn(), isPending: false }),
  useRevokeApiKey: () => ({ mutateAsync: vi.fn(), isPending: false }),
  useRotateApiKey: () => ({ mutateAsync: vi.fn(), isPending: false }),
  useCreateApiKey: () => ({ mutateAsync: vi.fn(), isPending: false }),
  useApiKeyStats: () => ({ data: undefined, isLoading: true }),
}));
vi.mock("@/lib/api/auth", async (orig) => ({
  ...(await orig<typeof import("@/lib/api/auth")>()),
  useUserDirectory: () => ({ data: new Map([["u1", { id: "u1", email: "ada@example.com", display_name: null }], ["u2", { id: "u2", email: "bob@example.com", display_name: null }]]) }),
}));

beforeAll(() => {
  globalThis.ResizeObserver = class { observe() {} disconnect() {} unobserve() {} } as unknown as typeof ResizeObserver;
  window.matchMedia = ((q: string) => ({ matches: false, media: q, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, onchange: null, dispatchEvent: () => false })) as unknown as typeof window.matchMedia;
});

describe("API Keys", () => {
  it("shows everyone's keys first, and your own keys in the second tab", () => {
    render(<MemoryRouter><ApiKeys /></MemoryRouter>);
    const all = screen.getByRole("tab", { name: /All keys/ });
    const yours = screen.getByRole("tab", { name: /Your keys/ });
    expect(all.getAttribute("aria-selected")).toBe("true");
    expect(within(all).getByText("2")).toBeTruthy();
    expect(within(yours).getByText("1")).toBeTruthy();
    expect(screen.getByText("billing-sync")).toBeTruthy();
    fireEvent.mouseDown(yours);
    expect(yours.getAttribute("aria-selected")).toBe("true");
    expect(screen.getByText("ci-runner")).toBeTruthy();
    expect(screen.queryByText("billing-sync")).toBeNull();
  });
});

describe("Sidebar", () => {
  it("groups the pages and has one API Keys entry and no personal usage page", () => {
    render(<MemoryRouter><SidebarProvider><AppSidebar /></SidebarProvider></MemoryRouter>);
    for (const g of ["Monitor", "Configure", "Analyze", "System"]) expect(screen.getByText(g)).toBeTruthy();
    expect(screen.getAllByRole("link", { name: /API Keys/ }).map((a) => a.getAttribute("href"))).toEqual(["/api-keys"]);
    expect(screen.queryByText(/My Usage/)).toBeNull();
  });

  it("keeps Alerts with the system pages and shows on every page how many rules are firing", () => {
    alerts.rules = [];
    const { unmount } = render(<MemoryRouter><SidebarProvider><AppSidebar /></SidebarProvider></MemoryRouter>);
    const system = screen.getByText("System").closest("[data-sidebar=group]") as HTMLElement;
    expect(within(system).getByRole("link", { name: /Alerts/ }).getAttribute("href")).toBe("/alerts");
    expect(within(screen.getByText("Monitor").closest("[data-sidebar=group]") as HTMLElement).queryByRole("link", { name: /Alerts/ })).toBeNull();
    expect(screen.queryByText(/firing/)).toBeNull();
    unmount();

    alerts.rules = [{ enabled: true, state: "firing" }, { enabled: true, state: "ok" }, { enabled: false, state: "firing" }];
    render(<MemoryRouter><SidebarProvider><AppSidebar /></SidebarProvider></MemoryRouter>);
    expect(screen.getByRole("link", { name: /Alerts/ })).toHaveTextContent("1 firing");
  });
});

describe("ApiKeys when the gateway has them off", () => {
  it("says how to turn them on instead of showing a 404", () => {
    yours.state = { data: undefined, isLoading: false, error: new GatewayApiError(404, "404 page not found") };
    render(<MemoryRouter><ApiKeys /></MemoryRouter>);
    expect(screen.getByText("API keys are off on this gateway")).toBeInTheDocument();
    expect(screen.getByText("TIDE_GATEWAY_API_KEYS_ENABLED=1")).toBeInTheDocument();
    expect(screen.queryByText(/404/)).not.toBeInTheDocument();
    yours.state = null;
  });
});
