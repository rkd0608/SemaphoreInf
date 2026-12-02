import { describe, expect, it } from "vitest";
import { firstRunSteps, recalledStarter, rememberStarter, starterById, STARTERS } from "./onboarding";
import { INSTALL_COMMAND } from "./marketing";

function memory(): Storage {
  const items = new Map<string, string>();
  return {
    get length() {
      return items.size;
    },
    clear: () => items.clear(),
    key: (i) => [...items.keys()][i] ?? null,
    getItem: (k) => items.get(k) ?? null,
    setItem: (k, v) => void items.set(k, v),
    removeItem: (k) => void items.delete(k),
  };
}

describe("onboarding", () => {
  it("maps every choice to a template init accepts", () => {
    for (const s of STARTERS) expect(["echo", "llm"]).toContain(s.template);
    expect(starterById("llm").template).toBe("llm");
    expect(starterById("nonsense").id).toBe("voice");
  });

  it("remembers the starter per organization", () => {
    const store = memory();
    rememberStarter("org_a", "llm", store);
    expect(recalledStarter("org_a", store).id).toBe("llm");
    expect(recalledStarter("org_b", store).id).toBe("voice");
  });

  it("survives storage that refuses access", () => {
    const refusing = { getItem: () => { throw new Error("denied"); }, setItem: () => { throw new Error("denied"); } };
    expect(() => rememberStarter("org_a", "llm", refusing)).not.toThrow();
    expect(recalledStarter("org_a", refusing).id).toBe("voice");
  });

  it("walks from install to a live session with the chosen template", () => {
    const echo = firstRunSteps(starterById("voice"));
    expect(echo[0]?.command).toBe(INSTALL_COMMAND);
    expect(echo.map((s) => s.command)).toContain("sema-app init my-app && cd my-app");
    expect(echo.at(-1)?.command).toBeUndefined();
    expect(firstRunSteps(starterById("llm")).map((s) => s.command)).toContain("sema-app init --template llm my-app && cd my-app");
  });
});
