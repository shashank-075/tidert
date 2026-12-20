import { describe, expect, it } from "vitest";
import { safeExternalHref } from "./safeHref";

describe("safeExternalHref", () => {
  it("allows https and loopback http urls", () => {
    expect(safeExternalHref("https://github.com/login/device")).toBe(
      "https://github.com/login/device",
    );
    expect(safeExternalHref("http://localhost:8080/auth")).toBe(
      "http://localhost:8080/auth",
    );
    expect(safeExternalHref("http://127.0.0.1:8000/callback")).toBe(
      "http://127.0.0.1:8000/callback",
    );
  });

  it("rejects javascript, data, and remote cleartext http urls", () => {
    expect(safeExternalHref("javascript:alert(document.domain)")).toBeNull();
    expect(safeExternalHref("JAVASCRIPT:alert(1)")).toBeNull();
    expect(safeExternalHref("data:text/html,<script>alert(1)</script>")).toBeNull();
    expect(safeExternalHref("http://evil.example.com/phish")).toBeNull();
    expect(safeExternalHref("")).toBeNull();
    expect(safeExternalHref(null)).toBeNull();
  });
});
