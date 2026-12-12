# Prepared Crusoe setup request

2026-12-12 ET. Draft for the account owner to send; no message or support request has been sent.
Contains project identifiers and public API facts, no keys. Do not paste API secrets into a reply.

Organization: `ebd79c37-e598-4b32-b6d0-5d57176afd0f`.
Project: `a5e9b16c-20c0-47ee-b0c6-83a71477af82` (`organic-climate-111`).

We are integrating Crusoe IaaS as a GPU host supplier for Semafore, a managed container/session
platform serving multiple customer applications. We requested **eight H100 GPUs total**, initially
one `h100-80gb-sxm-ib.8x` VM, not eight VMs. Your capacity API maps this VM to `num_slices: 2` of
`PROJECT_QUOTA_TYPE_MAXIMUM_VM_SLICES_VCPU_88_MEM_480_H100_SXM_80GB_4_IB`.

Please confirm:

1. Approval/status and correct quota units for that request. The project currently reports
   max/used/available all zero for that IaaS quota. Which location can actually supply one VM,
   and is a reservation or allocation arrangement required? The complete API result returned
   `us-east1-a`, `us-southcentral1-a` and `eu-iceland1-a`, all with `quantity: 0`. We understand
   quota approval and physical capacity are separate.
2. The supported **independently verifiable boot-image identity** chain. VM GET returns
   `instance_template_id`; template GET exposes `image_name`/`custom_image_name`, but not a
   resolved boot-image UUID/version. Does a template permanently bind the resolved image at
   template creation, or resolve the name/tag at each VM creation? Which API field proves the
   immutable image actually used for an existing VM? Can an immutable custom-image UUID be used
   in a template and read back with documented guarantees? The legacy create field is described
   as an ID but examples use `name:latest`; request syntax alone does not prove readback.
   We must not rely on mutable `latest` aliases or a VM's self-reported startup-script hash.
3. The supported private VM/NIC configuration and independently readable subnet, private address,
   transport partition and public-address absence. We need private workloads with outbound
   connectivity to the platform, default-deny ingress, controlled egress and DNS, without public
   application/SSH listeners. Confirm any IB-partition prerequisites for this product.
4. The account permissions and preparation quotas for a private qualified worker image and
   immutable template. Custom-image, instance-template and persistent-SSD quotas currently read
   zero. Please confirm which are consumed by the chosen image/OS-disk recipe and the minimum
   approved limits; we will freeze measured sizes rather than request arbitrary disk quantities.

We will prepare and qualify the driver/runtime/image and lifecycle ourselves after the provider
contracts above are clear. No production-readiness claim follows from account access or quota.
Please also describe options for two independently placed hosts later, for host maintenance and
failure tolerance. That would require at least sixteen GPUs with this VM size; it is a future
capacity discussion, not an authorization to purchase a commitment or launch extra machines.
