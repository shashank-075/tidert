import { beforeAll, describe, expect, it, vi } from "vitest";
import { render, screen } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { AppSidebar } from "@/components/admin/AppSidebar";
import { SidebarProvider } from "@/components/ui/sidebar";
import { extensionNav, extensionRoutes, datasetActions } from "@/lib/extensions";

describe("enterprise dashboard extension", () => {
  it("is loaded by the core registry", () => {
    expect(extensionRoutes.map((r) => r.path)).toEqual(["/replays", "/replays/:id"]);
    expect(extensionNav).toEqual([expect.objectContaining({ section: "Analyze", after: "Datasets", title: "Replays", url: "/replays" })]);
    expect(datasetActions).toHaveLength(1);
  });
});

const alerts = vi.hoisted(() => ({ rules: [] as { enabled: boolean; state: string }[] }));
vi.mock("@/lib/api/alerts", async (orig) => ({
  ...(await orig<typeof import("@/lib/api/alerts")>()),
  useAlerts: () => ({ data: { rules: alerts.rules } }),
}));

beforeAll(() => {
  globalThis.ResizeObserver = class { observe() {} disconnect() {} unobserve() {} } as unknown as typeof ResizeObserver;
  window.matchMedia = ((q: string) => ({ matches: false, media: q, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, onchange: null, dispatchEvent: () => false })) as unknown as typeof window.matchMedia;
});

describe("sidebar with the enterprise extension", () => {
  it("lists Replays right after Datasets in Analyze", () => {
    render(<MemoryRouter><SidebarProvider><AppSidebar /></SidebarProvider></MemoryRouter>);
    const links = screen.getAllByRole("link").map((a) => a.textContent?.trim());
    const at = links.indexOf("Datasets");
    expect(at).toBeGreaterThanOrEqual(0);
    expect(links[at + 1]).toBe("Replays");
    expect(links[at + 2]).toBe("Experiments");
  });
});
