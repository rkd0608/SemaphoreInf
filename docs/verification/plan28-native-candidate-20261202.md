# Plan 28 native campaign candidate, 2026-12-02 ET

The local CPU and H100 packs rebuilt from cached, hash-verified fixtures. Both contain identical
service and CLI binaries, RDS CA bundle, and ClickHouse host image. All 11 CPU and 41 GPU
artifact hashes matched. The same Linux binary is available as the in-region load client.
The release manifests and receipts are in
[`dist/plan28-candidate-20261202`](../../dist/plan28-candidate-20261202/result.json).
The CPU pack uses the RDS CA bytes from the H100 pack's historical inputs so both releases
share the same trust bundle.

| Local candidate file | SHA-256 |
| --- | --- |
| CPU release manifest | `e7037244420b1bae79d905ca30e99115f59e3ec4319bdfc2c9bc41ca44f6774a` |
| H100 release manifest | `184ecd28fc5cd3c6c3d65feff96b5e089d1b8bdf37d61138b2988956bfc093d9` |
| Runtime and artifact verification receipt | `74c71ed376d2f561b493d8b4c94777a5b1cc6eb859d9a7d75015001e5f6aa26a` |
| Window proposal | `af0fee16f79b4b237fab7c9cc1c5b4712f5c928d500238a5d354a4aba0173d2e` |
| Bake proposal | `d312a5dc37268ee0522c083c3459238c80018dfbcd3b23b0e69dd1b092bce938` |
| Source delta manifest | `0e9b3baa967926d47550ea65c6c19e083b10013b12004ef4461065f873ae0207` |
| Source diff from Phase 2b baseline `5becb82` | `fd0a5b64abdd933acdf140e43c7e116f398fa68b92e4912e53efbe13263e6639` |

The proposed native windows fit their respective ceilings arithmetically. The CPU product/load
window uses the browser WebRTC and TURN path. CPU faults run after GPU measurements. The H100
comparison window counts both dedicated raw controls. Recycle, capacity and soak use the
platform workers alone. The soak is budgeted at 5,580 seconds including 3,614 seconds of cadenced
client load. Upload, setup and release still need validation for this topology. Window inputs
and provisional budgets are in [the proposal](../../dist/plan28-candidate-20261202/window-proposal.json).
Offline closeout joins exact-plan receipts across CPU and GPU windows, verifies common runtime
and source identity, and preserves missing cases.

The combined suite now captures RDS primary identity before and after its existing failover
command and waits within the phase budget for a matching provider completion event. Combined
bootstrap verifies the role setting on a fresh direct connection after migration. The compiled
probe observed `0 ms` from `default` before migration and `5000 ms` from `user` afterward on local
PostgreSQL 17. The database was stopped and the job settled. Retained inventory now reads the
applied stack's ECR namespace, pages all repositories and image states, and saves in-scope records.
AWS calls were simulated in verification. [RDS events](https://docs.aws.amazon.com/AmazonRDS/latest/APIReference/API_DescribeEvents.html)
and [ECR image states](https://docs.aws.amazon.com/cli/latest/reference/ecr/describe-images.html).

The CPU delivery window includes private upload and public import probes. Each worker hashes
the mounted fixture before serving. The receipt joins the upload or import result to the
deployed artifact, a first useful reply and settled usage. If the import CLI stops waiting,
the runner checks and cancels only a known job for its own app. The campaign stops progression
when the job's terminal state is unverified. The API enables only the fixture's
`huggingface.co` host for that window. The public asset is the 659-byte config pinned to
the model pack's exact repository commit and checked against its cached bytes.
Successful hosted transfer awaits verification.
[Pinned public fixture](https://huggingface.co/Qwen/Qwen2.5-0.5B-Instruct/resolve/7ae557604adf67be50417f59c2c2f167def9a775/config.json).

The private delivery workload now intentionally withholds the second local file. It verifies
that the first file's offset is committed, restores the missing file, and resumes the same
manifest. An unchanged deployment requires a complete pre-upload status and the same
app incarnation, artifact and active revision. The changed manifest starts with only its
shared file reusable. It stages and promotes a new revision using the same image. Each
first useful reply joins to one metered session on the expected revision and incarnation.
The receipt uses server offsets and the CLI's completed-file skip behavior. Hosted wire
byte counts and interruption caused by transport loss remain unobserved. The provisional
CPU delivery allocation increased to 1,500 seconds, with team and Console windows each
reduced by 300 seconds to preserve the 14,250-second proposal.

The CPU team workload also promotes the second signed-in person to developer and checks the
five-minute try-key limit, grant minting, creator revocation, and natural short-key expiry.
Refusal requires the expected HTTP 403 or 401 in the CLI diagnostic. The checks never save
the minted credentials to the receipt. Hosted execution remains pending.

The localstack/staging/bake regression ran 665 passing tests with one optional skip.
Offline Terraform validation, shell syntax, lint, and whitespace checks passed. An earlier
unrestricted test selection failed collection on engine-only optional dependencies. The
sandboxed staging regression could not bind loopback sockets. The final targeted regression
ran with loopback access. Logs and the compiled readback receipt are under
`/private/tmp/p28-all-case-prep-20261201`.

The candidate remains offline. Hosted product, delivery and security coverage, full retained
inventory, and hosted D4 qualification remain open. The bake proposal pins local bytes for
one H100 and the selected vLLM pre-pull. It still requires current image, project/subnet, quota,
operator CIDR, exact-diff review and fresh approval. No hosted bake, cloud runtime, IAM mutation,
push or paid launch occurred. [Campaign requirements](../plan/28-deployment-recycle-economics.md#remaining-work-for-the-complete-campaign).
