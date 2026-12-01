# Q-009 read-only inventory and first hardening change

2026-12-01 ET. The user explicitly approved the read-only inventory in this
chat. All inventory jobs have exited and settled. Inventory itself made no
provider changes or paid resource creations. Raw record hashes and the exact
targets are in `plan28-q009-inventory-20261201.json`.

AWS reads used the existing process-only `w0-console` bridge and verified
account `014498623375`. The AWS MCP identity check separately failed with
invalid or expired credentials. The local bridge worked. Complete paginated
lists in `eu-north-1` returned empty instance, volume, RDS instance and ELBv2
load-balancer lists. Security groups were also inventoried. This is a scoped
inventory, not an assertion that the account has no resources in other
services or Regions.

Nebius reads cover project `project-e00grpdppr00rfn67esey8` in `eu-north1`.
Complete instance and disk lists returned empty. Service accounts, security
groups, rules, controller group memberships and group permits were read.
The membership listing consumed both pages for tenant editors and the one
page for the dedicated project group. A sandbox DNS failure on the final
membership lookup was followed by a successful permitted network read.

## Confirmed configuration

- Standing worker group `vpcsecuritygroup-e00ddc5a11j8qbt36f` has one rule,
  `vpcsecurityrule-e00t0syawtgewf0123`, version `5`. It allows stateful TCP
  ingress from `0.0.0.0/0` to port `18443`, priority `100`, status `READY`.
- Controller `serviceaccount-e00txs1ygf4hhjpqxr` is active. Membership
  `groupmembership-e00j3kmnnq6mtrgjtq` joins tenant editors
  `group-e00dq4ap9z763s4x24`. That group grants tenant-wide `editor` and
  `mysterybox.payload-viewer` through two permits.
- The controller also has membership `groupmembership-e00y22wsgygjfetjep`
  in project group `group-e00ktavt21ama35vsh`. Its permit grants `admin`
  on this project. The earlier [permission test](r7-permission-test-20261124.md)
  demonstrated attached-worker-identity creation after this grant.
- The tenant editors listing also contains worker identity
  `serviceaccount-e00cr8zx214mm31x8b`, membership
  `groupmembership-e00yzhhx6empp6t83q`. Removing the controller membership
  alone will leave this worker privilege exposure open. A replacement worker
  policy needs its registry/storage dependencies checked before removal.
- The default security group has broad stateless ingress and egress rules.
  No current instances were present in this project's inventory. Subnet
  `vpcsubnet-e00brjgpz749kg4r52` is `READY`, uses network
  `vpcnetwork-e00kskh1g1q5y9qfpq`, private CIDR `10.0.0.0/13` and the
  default route table. No default group or shared subnet change is proposed.

## First change, separately approved and applied

The user approved these two changes in this chat. Execution passed every live
precondition below, completed both deletions, and read back an empty standing
rule list and a controller group list containing only the dedicated project
group. Its project admin permit was unchanged. `change-result.json` records
`status: verified`; the registered job settled. No paid resources were created.

1. Re-read the standing rule, both controller memberships and project admin
   permit. Abort if any target, version, parent, member or permit differs
   from this inventory. Re-list instances and abort if consumers have appeared.
2. Delete only `vpcsecurityrule-e00t0syawtgewf0123` using
   `nebius vpc security-rule delete --id vpcsecurityrule-e00t0syawtgewf0123`.
3. Delete only the controller's tenant editors membership using
   `nebius iam group-membership delete --id groupmembership-e00j3kmnnq6mtrgjtq`.
4. Read back complete rule/member/permit lists. Require the standing group
   to have no ingress rule and the controller to retain only its existing
   project group among these memberships. Retain records of each operation.

This removes the standing public port and the controller's tenant-wide
editor/payload access. It retains broad project admin. The current
[Nebius role reference](https://docs.nebius.com/iam/authorization/roles)
supports project/resource scoped permits, but does not establish a narrower
VM identity-attachment role. The retained grant must not be described as
minimum privilege. Shared group permits and other members are untouched.

If restoration is explicitly requested, recreate the rule from its captured
spec under the same parent and recreate the controller membership in tenant
editors. Newly created resources will have different IDs. Do not restore
broad access automatically after a later failure.

Plan 27 section 5 requires separate approval for the change after inventory.
The recorded approval authorizes only the two applied deletions, without paid
launch or teardown. Worker
identity restriction, per-run egress allowlisting and hosted private-worker
proof remain open.
