import { beforeAll, describe, expect, it, vi } from "vitest";
import { render, screen } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import Plans from "./Plans";

const plan = {
  id: "team",
  name: "Team",
  description: "",
  is_default: false,
  quota_def: { requests: { per_day: { limit: 500 } }, concurrent_sessions: 3 },
  allowed_categories: null,
  created_at: "2026-12-01T00:00:00Z",
  updated_at: "2026-12-01T00:00:00Z",
};

vi.mock("@/lib/api/plans", async (orig) => ({
  ...(await orig<typeof import("@/lib/api/plans")>()),
  usePlans: () => ({ data: [plan], isLoading: false, error: null }),
  useCreatePlan: () => ({ mutateAsync: vi.fn(), isPending: false }),
  useUpdatePlan: () => ({ mutateAsync: vi.fn(), isPending: false }),
  useDeletePlan: () => ({ mutateAsync: vi.fn(), isPending: false }),
}));
vi.mock("@/lib/api/categories", async (orig) => ({
  ...(await orig<typeof import("@/lib/api/categories")>()),
  useCredentialCategories: () => ({ data: { rows: [] }, isLoading: false, error: null }),
}));

beforeAll(() => {
  globalThis.ResizeObserver = class { observe() {} disconnect() {} unobserve() {} } as unknown as typeof ResizeObserver;
  window.matchMedia = ((q: string) => ({ matches: false, media: q, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, onchange: null, dispatchEvent: () => false })) as unknown as typeof window.matchMedia;
});

describe("Plans", () => {
  it("shows how many conversations a plan lets a user keep open", () => {
    render(<MemoryRouter><Plans /></MemoryRouter>);
    expect(screen.getByText(/3 conversations open/)).toBeTruthy();
  });
});
