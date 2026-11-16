# ADR-080 Named provider profiles for prepared workers

Accepted 2026-11-16 for the first PROV-01 implementation.

- The controller registers provider constructors by name. Docker, exec and the
  environment-configured EC2 path keep their existing entry points.
- A controller can instead select one named entry from an operator-owned JSON catalog
  with `--provider-catalog PATH --provider-profile NAME`. The selected profile covers
  one cluster, which keeps the existing allocator's reconciliation and pricing scope.
  The catalog checks every entry before loading the selected provider's credentials.
  The first catalog adapter is EC2.
- A catalog entry contains `name`, `provider`, `pricing` and the provider's typed
  `config` block. EC2 pins the account, region, availability zone, instance type, AMI,
  private subnet, VPC, security group, instance profile, worker bootstrap and exact
  declared GPU type and count. Catalog pricing supplies the existing reservation ledger
  in integer currency micros per hour. Launcher and observer credentials come from
  their existing separate process sources.
- Before recording an intent for a prepared revision, the allocator checks placement
  against that exact revision, including staged candidates. EC2 checks the declared
  GPU shape and refuses GPU allocations until the prepared worker supports GPU slots.
  A WebRTC revision requires an ICE UDP port. A refusal consumes no reservation and
  makes no provider create call. The scaler counts the revision as unallocatable.
- EC2 sets the catalog zone on launch and checks the observed zone during
  reconciliation. The existing account, region and subnet placement key stays stable.
  The identity observer can pin the zone with `SEMA_WORKER_EC2_ZONE`.
  [EC2 launch parameters](https://docs.aws.amazon.com/AWSEC2/latest/APIReference/API_RunInstances.html)

## Operator configuration

Example values are illustrative. Supply the pinned private network, verified AMI and
agent checksum for the intended cluster.

```json
{
  "profiles": [
    {
      "name": "staging-cpu",
      "provider": "ec2",
      "pricing": {
        "instance_micros_per_hour": 75000,
        "gpu_micros_per_hour": 0
      },
      "config": {
        "region": "us-east-1",
        "availability_zone": "us-east-1a",
        "account": "012345678901",
        "instance_type": "t3.small",
        "image": "ami-0abc",
        "subnet": "subnet-private",
        "vpc": "vpc-1",
        "security_group": "sg-worker",
        "instance_profile": "arn:aws:iam::012345678901:instance-profile/worker",
        "gpu": {"type": "", "count": 0},
        "billing": {"increment_seconds": 1, "minimum_seconds": 60},
        "control_url": "https://api.example.test",
        "agent_path": "/opt/semaphore/sema-app",
        "agent_sha256": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
        "app_port": 18080,
        "ingress_port": 18443,
        "ice_udp_port": 40000
      }
    }
  ]
}
```

Add the catalog flags to the existing `sema-app controller` invocation. Set pricing
in the catalog entry. Continue to configure the API's observer for the same EC2 profile.

The example billing policy is illustrative. Use the provider's terms for the pinned
profile. [ADR-081](0081-prepared-worker-capabilities.md) defines the capability
declaration and placement rules. Automatic profile ranking is part of INTEL-04.
Hosted GPU readiness is CORE-02b/c and CORE-06.
