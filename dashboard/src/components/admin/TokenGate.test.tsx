import { afterEach, describe, expect, it, vi } from "vitest";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { TokenGate } from "./TokenGate";
import { GatewayApiError } from "@/lib/api/client";

const apiMock = vi.fn();
vi.mock("@/lib/api/client", async () => {
  const actual = await vi.importActual<typeof import("@/lib/api/client")>("@/lib/api/client");
  return { ...actual, api: (...a: unknown[]) => apiMock(...a) };
});

afterEach(() => {
  sessionStorage.clear();
  apiMock.mockReset();
});

function signInWith(key: string) {
  fireEvent.change(screen.getByLabelText("Admin key"), { target: { value: key } });
  fireEvent.click(screen.getByRole("button", { name: /admin key/i }));
}

vi.mock("@/lib/appConfig", async () => {
  const actual = await vi.importActual<typeof import("@/lib/appConfig")>("@/lib/appConfig");
  return { ...actual, appConfig: () => actual.mergeConfig({ brand: { name: "Acme AI", tagline: "Console des modèles" } }) };
});

describe("sign-in", () => {
  it("shows the installation's brand and no product name", () => {
    render(<TokenGate><div>the admin</div></TokenGate>);
    expect(screen.getByText("Acme AI")).toBeTruthy();
    expect(screen.getByText("Console des modèles")).toBeTruthy();
    expect(document.body.textContent).not.toMatch(/tide/i);
    expect(screen.getByLabelText("Admin key").getAttribute("placeholder")).not.toMatch(/tide/i);
  });

  it("lets an administrator in, and asks the gateway rather than reading the token", async () => {
    apiMock.mockResolvedValue({});
    render(<TokenGate><div>the admin</div></TokenGate>);
    signInWith("op-key-0123456789abcdef0123456789");
    await waitFor(() => expect(screen.getByText("the admin")).toBeTruthy());
    expect(apiMock).toHaveBeenCalledWith("/admin/settings/runtime");
  });

  it("keeps out a signed-in user who does not administer the gateway", async () => {
    apiMock.mockRejectedValue(new GatewayApiError(403, null, "forbidden"));
    render(<TokenGate><div>the admin</div></TokenGate>);
    signInWith("a-user-token");
    await waitFor(() => expect(screen.getByText(/does not administer the gateway/)).toBeTruthy());
    expect(screen.queryByText("the admin")).toBeNull();
    expect(sessionStorage.getItem("gateway_token")).toBeNull();
  });

  it("signs in with a one-time code from the address and removes it from the address at once", async () => {
    window.history.replaceState(null, "", "/dashboard/providers#code=abc_DEF-123");
    apiMock.mockImplementation((path: string) =>
      Promise.resolve(path === "/admin/local-sign-in" ? { token: "tide-local-session" } : {}),
    );
    render(<TokenGate><div>the admin</div></TokenGate>);
    expect(window.location.hash).toBe("");
    expect(window.location.pathname).toBe("/dashboard/providers");
    await waitFor(() => expect(screen.getByText("the admin")).toBeTruthy());
    expect(apiMock).toHaveBeenCalledWith("/admin/local-sign-in", {
      method: "POST",
      body: { code: "abc_DEF-123" },
      unauthenticated: true,
    });
    expect(apiMock.mock.calls.filter((c) => c[0] === "/admin/local-sign-in")).toHaveLength(1);
    expect(sessionStorage.getItem("gateway_token")).toBe("tide-local-session");
  });

  it("explains a refused code and offers the other ways in", async () => {
    window.history.replaceState(null, "", "/#code=used");
    apiMock.mockRejectedValue(new GatewayApiError(401, null, "this sign-in code is unknown, already used or expired"));
    render(<TokenGate><div>the admin</div></TokenGate>);
    await waitFor(() => expect(screen.getByText(/already used or expired/)).toBeTruthy());
    expect(window.location.hash).toBe("");
    fireEvent.click(screen.getByRole("button", { name: /back to sign-in/i }));
    expect(screen.getByLabelText("Admin key")).toBeTruthy();
    expect(screen.queryByText("the admin")).toBeNull();
  });

  it("says so when the credential is refused", async () => {
    apiMock.mockRejectedValue(new GatewayApiError(401, null, "unauthorized"));
    render(<TokenGate><div>the admin</div></TokenGate>);
    signInWith("wrong");
    await waitFor(() => expect(screen.getByText(/refused or has expired/)).toBeTruthy());
  });
});
