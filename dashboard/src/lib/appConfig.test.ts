import { describe, expect, it } from "vitest";
import { applyBrand, hexToHslVar, mergeConfig } from "./appConfig";

describe("runtime config", () => {
  it("fills what the file leaves out and ignores a half-set identity provider", () => {
    const c = mergeConfig({ brand: { name: "Acme AI" }, auth: { oidc: { issuer: "https://id.acme.test", client_id: "" } } });
    expect(c.brand.name).toBe("Acme AI");
    expect(c.gateway_url).toBe("");
    expect(c.auth.admin_key).toBe(true);
    expect(c.auth.oidc).toBeUndefined();
  });
  it("keeps a complete identity provider", () => {
    const c = mergeConfig({ auth: { admin_key: false, oidc: { issuer: "https://id.acme.test", client_id: "dash" } } });
    expect(c.auth.admin_key).toBe(false);
    expect(c.auth.oidc?.client_id).toBe("dash");
  });
  it("shows TideRT, its mark and its tab icon until the installation names itself", () => {
    for (const raw of [{}, { brand: { name: "", logo_url: "", favicon_url: "" } }, "nonsense", null]) {
      const b = mergeConfig(raw).brand;
      expect(b.name).toBe("TideRT");
      expect(b.tagline).toBe("Gateway");
      expect(b.logo_url).toMatch(/tidert-mark|^data:image\/svg\+xml/);
      expect(b.favicon_url).toMatch(/tidert-mark|^data:image\/svg\+xml/);
    }
    expect(mergeConfig(null).auth.admin_key).toBe(true);
  });
  it("never puts the TideRT mark next to another installation's name", () => {
    const b = mergeConfig({ brand: { name: "Acme AI", tagline: "Console" } }).brand;
    expect(b.name).toBe("Acme AI");
    expect(b.tagline).toBe("Console");
    expect(b.logo_url).toBeUndefined();
    expect(b.favicon_url).toBeUndefined();
    const own = mergeConfig({ brand: { name: "Acme AI", logo_url: "/brand/logo.svg" } }).brand;
    expect(own.logo_url).toBe("/brand/logo.svg");
    expect(own.favicon_url).toBeUndefined();
  });
  it("links each page to the TideRT docs, never for another installation unless it gives its own", () => {
    expect(mergeConfig({}).brand.docs_url).toBe("https://tidert.dev/docs/gateway");
    expect(mergeConfig({ brand: { name: "Acme AI" } }).brand.docs_url).toBeUndefined();
    expect(mergeConfig({ brand: { name: "Acme AI", docs_url: "https://docs.acme.test" } }).brand.docs_url).toBe("https://docs.acme.test");
    expect(mergeConfig({ brand: { name: "Acme AI", docs_url: "javascript:alert(1)" } }).brand.docs_url).toBeUndefined();
  });
  it("drops the TideRT tab icon of the page for an installation without its own", () => {
    document.head.innerHTML = '<link rel="icon" href="/tidert-mark.svg">';
    applyBrand(mergeConfig({ brand: { name: "Acme AI" } }));
    expect(document.title).toBe("Acme AI");
    expect(document.querySelector("link[rel='icon']")).toBeNull();
    applyBrand(mergeConfig({ brand: { name: "Acme AI", favicon_url: "https://acme.example/f.svg" } }));
    expect(document.querySelector<HTMLLinkElement>("link[rel='icon']")?.href).toBe("https://acme.example/f.svg");
  });
  it("turns a hex colour into the theme's HSL form", () => {
    expect(hexToHslVar("#22c55e")).toBe("142 71% 45%");
    expect(hexToHslVar("#000000")).toBe("0 0% 0%");
    expect(hexToHslVar("green")).toBeNull();
  });
});
