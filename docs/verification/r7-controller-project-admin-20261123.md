# Controller project admin for VM identity attachment

2026-11-23 America/New_York; provider timestamps UTC Nov24. User explicitly approved project-scoped admin for the dedicated group and adding only the controller SA after automatic approval review blocked the initial broad grant. No workaround or retry preceded that approval.

Basis: https://docs.nebius.com/tunnels/quickstart prerequisites explicitly require admin to create a VM with an attached service account. Retry6 exact request attached worker SA; controller had only tenant editor and mysterybox.payload-viewer. Audit did not expose the failed authorization check.

Applied through Nebius CLI and verified by fresh read-back:

- Group group-e00ktavt21ama35vsh, semaphore-controller-vm-identity-admin, parent project-e00grpdppr00rfn67esey8.
- Permit accesspermit-e00kw7te7fpwwmtqam: role admin, resource_id project-e00grpdppr00rfn67esey8. Created2026-11-24T00:45:52.730373Z.
- Membership groupmembership-e00y22wsgygjfetjep: only serviceaccount-e00txs1ygf4hhjpqxr (nebius-controller-sa, active=true). Created2026-11-24T00:46:08.910746Z.

Complete permit/member listings returned no continuation token. Controller list-member-of now includes the existing tenant editors group and this new project group. This is broad administration within this project, not tenant admin. No existing editors permits/memberships were modified. No keys were rotated, controller restarted, VM created, paid check run or budget authorization renewed.

The permission configuration is verified; successful worker creation and R7 serving remain unverified. Both retry5 and retry6 suite claims are consumed; do not rerun them. A new exact bounded launch or fresh suite packet needs user direction.

Rollback only if requested: delete membership groupmembership-e00y22wsgygjfetjep, then permit accesspermit-e00kw7te7fpwwmtqam and empty group group-e00ktavt21ama35vsh.
