import { readFileSync, readdirSync, statSync } from "node:fs";
import { join } from "node:path";
import { describe, it, expect } from "vitest";
import { fireEvent, render, screen } from "@testing-library/react";
import { Paged } from "./Paged";

function sources(dir: string): string[] {
  return readdirSync(dir).flatMap((name) => {
    const path = join(dir, name);
    if (statSync(path).isDirectory()) return sources(path);
    return /\.tsx$/.test(name) && !/\.test\.tsx$/.test(name) ? [path] : [];
  });
}

describe("tables", () => {
  it("show 20 rows a page and move with previous and next", () => {
    const rows = Array.from({ length: 45 }, (_, i) => `row ${i + 1}`);
    render(<Paged rows={rows}>{(page) => <ul>{page.map((r) => <li key={r}>{r}</li>)}</ul>}</Paged>);
    expect(screen.getAllByRole("listitem")).toHaveLength(20);
    expect(screen.getByText("row 1")).toBeTruthy();
    fireEvent.click(screen.getByText("Next →"));
    fireEvent.click(screen.getByText("Next →"));
    expect(screen.getAllByRole("listitem")).toHaveLength(5);
    expect(screen.getByText("row 45")).toBeTruthy();
    fireEvent.click(screen.getByText("← Previous"));
    expect(screen.getByText("row 21")).toBeTruthy();
  });

  it("show no pager when everything fits on one page", () => {
    render(<Paged rows={["a", "b"]}>{(page) => <ul>{page.map((r) => <li key={r}>{r}</li>)}</ul>}</Paged>);
    expect(screen.queryByText("Next →")).toBeNull();
  });

  it("are all paged: a screen never lists rows without end", () => {
    const unpaged = sources("src")
      .filter((path) => !path.endsWith(join("components", "ui", "table.tsx")))
      .filter((path) => /<table\b/.test(readFileSync(path, "utf8")))
      .filter((path) => !/<Paged\b|<Pager\b/.test(readFileSync(path, "utf8")));
    expect(unpaged).toEqual([]);
  });
});
