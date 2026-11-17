# Nebius private CPU worker smoke

This root manages one `cpu-d3/2vcpu-8gb` VM and one 20 GiB boot disk
in an existing staging project and subnet. The boot image ID is pinned.
The network interface requests a private IPv4 only. The disk and VM
are distinct resources with the same run label.

This is the machine lifecycle slice of [ADR-088](../../../docs/adr/0088-nebius-second-provider.md).
The control plane, enrollment, public HTTPS, TURN and W0 fixtures need
the hosted integration before using the VM as a SemaphoreInf worker.

## Verify and run

1. Verify the project, subnet and CPU preset with
   [the project preflight](../../../docs/verification/nebius-provider-preflight-20261117.md).
2. In a private per-run Terraform directory, freeze the project, subnet,
   exact public boot image and unique run ID in `smoke.tfvars.json`.
   Load the short-lived CLI access token into Terraform through the
   ephemeral `TF_VAR_nebius_access_token` environment variable.
3. Initialize with the pinned provider lock and run
   `terraform plan -var-file=smoke.tfvars.json -out=smoke.tfplan`.
   Require exactly one instance and its disk. Record the plan SHA and
   the estimate before applying. Register the active run and cleanup path.
4. Apply the saved plan, inspect the returned instance ID with the
   preflight's `--instance` flag, and record the exact observed resources.
5. Run `terraform destroy -var-file=smoke.tfvars.json` after the smoke,
   including a failed apply. Check the VM and disk directly through
   Nebius using their IDs, and check for any remaining run-owned records
   before clearing the registration. Keep local state until teardown is verified.

Run `terraform test` for an offline assertion of the instance shape,
private interface, ownership labels and exact image. See the
[first plan and fixture rehearsal](../../../docs/verification/nebius-w0-preparation-20261117.md).
