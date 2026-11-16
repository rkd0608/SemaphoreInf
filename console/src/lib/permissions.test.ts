import { describe, expect, it } from "vitest";
import { can } from "./permissions";

describe("can", () => {
  it.each([
    ["viewer", "read", true],
    ["viewer", "deploy", false],
    ["developer", "deploy", true],
    ["developer", "manage_team", false],
    ["admin", "manage_team", true],
    ["admin", "manage_keys", true],
    ["admin", "archive", false],
    ["developer", "manage", false],
    ["admin", "manage", true],
    ["admin", "rename", false],
    ["owner", "rename", true],
    ["owner", "archive", true],
    ["owner", "invite_admin", true],
    ["admin", "invite_admin", false],
    ["stranger", "read", false],
  ] as const)("%s %s -> %s", (role, action, want) => {
    expect(can(role, action)).toBe(want);
  });
});
