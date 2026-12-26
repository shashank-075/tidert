import { describe, it, expect } from "vitest";
import { render, screen } from "@testing-library/react";
import { StatCard } from "./Primitives";

describe("StatCard", () => {
  it("writes a highlighted figure in a text colour, never in the pale accent fill", () => {
    for (const accent of ["primary", "accent", "warning", "destructive"] as const) {
      const { unmount } = render(<StatCard label="Tokens" value={`v-${accent}`} accent={accent} />);
      const classes = screen.getByText(`v-${accent}`).className.split(/\s+/);
      expect(classes).not.toContain("text-accent");
      expect(classes.some((c) => /^text-(primary|accent-foreground|warning|destructive)$/.test(c))).toBe(true);
      unmount();
    }
  });
});
