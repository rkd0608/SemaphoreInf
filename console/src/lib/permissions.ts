// What the console shows for each role. The API enforces the real rules; this only hides
// controls that would be refused.
// "manage" also covers reading members, invitations, keys and the audit log: the API limits those
// reads to admins and owners.
export type Action = "read" | "deploy" | "manage" | "manage_team" | "manage_keys" | "invite_admin" | "rename" | "archive";

const RANK: Readonly<Record<string, number>> = { viewer: 1, developer: 2, admin: 3, owner: 4 };
const REQUIRED: Readonly<Record<Action, number>> = {
  read: 1,
  deploy: 2,
  manage: 3,
  manage_team: 3,
  manage_keys: 3,
  rename: 4,
  invite_admin: 4,
  archive: 4,
};

export function can(role: string | undefined, action: Action): boolean {
  return (RANK[role ?? ""] ?? 0) >= REQUIRED[action];
}

export const ASSIGNABLE_ROLES = ["viewer", "developer", "admin"] as const;
