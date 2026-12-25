import { describe, expect, it } from "vitest";
import { dur } from "./format";

describe("dur", () => {
  it("never rounds a short duration down to zero", () => {
    expect(dur(0.42)).toBe("420µs");
    expect(dur(1.7)).toBe("1.7ms");
    expect(dur(9.96)).toBe("10ms");
    expect(dur(250.4)).toBe("250ms");
    expect(dur(1500)).toBe("1.5s");
    expect(dur(0)).toBe("0ms");
  });
});
