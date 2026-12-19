package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/kms"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/semaphoreinf/platform/console"
	"github.com/semaphoreinf/platform/pkg/agent"
	"github.com/semaphoreinf/platform/pkg/appapi"
	"github.com/semaphoreinf/platform/pkg/appartifact"
	"github.com/semaphoreinf/platform/pkg/appcontrol"
	"github.com/semaphoreinf/platform/pkg/appsecret"
	"github.com/semaphoreinf/platform/pkg/appspec"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
	"github.com/semaphoreinf/platform/pkg/gateway"
	"github.com/semaphoreinf/platform/pkg/ingress"
	"github.com/semaphoreinf/platform/pkg/metrics"
	"github.com/semaphoreinf/platform/pkg/provider/dockerprov"
	"github.com/semaphoreinf/platform/pkg/provider/ec2prov"
	"github.com/semaphoreinf/platform/pkg/provisioning"
	"github.com/semaphoreinf/platform/pkg/webconsole"
)

// Durable platform processes (ADR-057, ADR-058). Secrets come from the environment only:
// SEMA_APP_DSN, SEMA_APP_ADMIN_TOKEN, SEMA_APP_SECRET_KEY.
var durableCommands = map[string]bool{"migrate": true, "api": true, "agent": true, "durable-gateway": true, "controller": true}

const defaultAppMigrations = "infra/migrations/0004_app_directory.sql,infra/migrations/0005_app_registry.sql,infra/migrations/0006_app_allocations.sql,infra/migrations/0007_agent_tokens.sql,infra/migrations/0008_app_waiters.sql,infra/migrations/0009_allocation_endpoint.sql,infra/migrations/0010_app_organizations.sql,infra/migrations/0011_app_deployment_revisions.sql,infra/migrations/0012_local_rollout_workers.sql,infra/migrations/0013_local_rollback.sql,infra/migrations/0014_local_traffic_controls.sql,infra/migrations/0015_org_usage_index.sql,infra/migrations/0016_org_usage_window.sql,infra/migrations/0017_app_session_grants.sql,infra/migrations/0018_app_hosted_identity.sql,infra/migrations/0019_app_organization_archive.sql,infra/migrations/0020_app_invitation_lifecycle.sql,infra/migrations/0021_app_service_key_rotation_audit.sql,infra/migrations/0022_app_service_key_permissions.sql,infra/migrations/0023_app_session_duration_policy.sql,infra/migrations/0024_app_revision_image_identity.sql,infra/migrations/0025_local_startup_reports.sql,infra/migrations/0026_app_cli_auth.sql,infra/migrations/0027_app_artifact_preparation.sql,infra/migrations/0028_app_worker_enrollment.sql,infra/migrations/0029_app_worker_readiness.sql,infra/migrations/0030_app_replica_ingress.sql,infra/migrations/0031_allocation_intent.sql,infra/migrations/0032_allocation_children.sql,infra/migrations/0033_worker_stop_receipts.sql,infra/migrations/0034_org_fleet_limits.sql,infra/migrations/0035_replica_timeline.sql,infra/migrations/0036_allocation_timeline.sql,infra/migrations/0037_webrtc_attachments.sql,infra/migrations/0038_org_cache_volumes.sql,infra/migrations/0039_app_output_opt_in.sql,infra/migrations/0040_recycle_failure_reports.sql,infra/migrations/0041_usage_export.sql,infra/migrations/0042_org_queue_limits.sql,infra/migrations/0043_org_staged_deployment_limits.sql,infra/migrations/0044_org_gpu_type_limits.sql,infra/migrations/0045_prepared_fleet_order.sql,infra/migrations/0046_app_fleet_budgets.sql,infra/migrations/0047_operator_worker_release.sql,infra/migrations/0048_org_session_end.sql,infra/migrations/0049_resident_session_detach.sql,infra/migrations/0050_resident_webrtc_relays.sql,infra/migrations/0051_worker_private_route.sql,infra/migrations/0052_session_timing.sql,infra/migrations/0053_placement_blocks.sql,infra/migrations/0054_fair_waiters.sql,infra/migrations/0055_cli_session_lifetime.sql,infra/migrations/0056_session_reroute.sql,infra/migrations/0057_hosted_session_revocation.sql,infra/migrations/0058_cli_device_sign_in.sql,infra/migrations/0059_event_outbox.sql,infra/migrations/0060_console_reads.sql,infra/migrations/0061_event_stream.sql,infra/migrations/0062_app_log_batches.sql,infra/migrations/0063_worker_route_reach.sql,infra/migrations/0064_session_measures.sql,infra/migrations/0065_cost_attribution.sql,infra/migrations/0066_worker_replacements.sql,infra/migrations/0067_placement_artifacts.sql,infra/migrations/0068_allocation_catalog_placement.sql,infra/migrations/0069_replica_running_image.sql,infra/migrations/0070_placement_image_ref.sql,infra/migrations/0071_placement_copy_cleanup.sql,infra/migrations/0072_outbox_waiting_and_deployments.sql,infra/migrations/0073_create_operation.sql,infra/migrations/0074_org_app_delete.sql,infra/migrations/0075_service_key_creator.sql,infra/migrations/0076_org_registry_limit.sql,infra/migrations/0077_app_incarnations.sql,infra/migrations/0078_release_evidence.sql,infra/migrations/0079_public_artifact_imports.sql,infra/migrations/0080_capacity_notifications.sql,infra/migrations/0081_idle_transaction_timeout.sql,infra/migrations/0082_managed_deployments.sql,infra/migrations/0083_build_source_intents.sql,infra/migrations/0084_build_source_uploads.sql,infra/migrations/0085_build_executor_leases.sql,infra/migrations/0086_build_launch_intents.sql,infra/migrations/0087_build_publications.sql,infra/migrations/0088_build_vm_dispatch.sql,infra/migrations/0089_build_transfers.sql,infra/migrations/0090_default_app_logs.sql,infra/migrations/0091_build_logs.sql,infra/migrations/0092_provider_supply.sql,infra/migrations/0093_worker_hosts.sql,infra/migrations/0094_host_enrollment.sql,infra/migrations/0095_host_runtime_ports.sql,infra/migrations/0096_model_api_credit.sql,infra/migrations/0097_function_admission.sql,infra/migrations/0098_artifact_storage_quota.sql,infra/migrations/0099_managed_preparation_outcomes.sql,infra/migrations/0100_replacement_allocation.sql,infra/migrations/0101_host_device_health.sql,infra/migrations/0102_host_device_clear.sql,infra/migrations/0103_artifact_preparation_attempts.sql,infra/migrations/0104_allocation_weight_progress.sql,infra/migrations/0105_revision_start_guard.sql,infra/migrations/0106_revision_image_cuda.sql,infra/migrations/0107_compute_billing.sql,infra/migrations/0108_realtime_grants.sql,infra/migrations/0109_admit_v2_realtime_grants.sql,infra/migrations/0110_model_catalog.sql,infra/migrations/0111_catalog_prices.sql,infra/migrations/0112_catalog_loss_cap.sql,infra/migrations/0113_realtime_session_billing.sql,infra/migrations/0114_unified_credit_floor.sql,infra/migrations/0115_catalog_licence_classes.sql,infra/migrations/0116_catalog_intake.sql,infra/migrations/0120_catalog_dedicated_copies.sql,infra/migrations/0121_session_billing_payer_reads.sql,infra/migrations/0122_console_funnel.sql,infra/migrations/0125_refusal_demand.sql,infra/migrations/0126_rate_buckets.sql,infra/migrations/0127_controller_leaders.sql,infra/migrations/0128_startup_caches.sql"

func runDurable(command string, args []string) error {
	flags := flag.NewFlagSet("sema-app "+command, flag.ContinueOnError)
	migrations := flags.String("migrations", defaultAppMigrations, "directory schema files")
	id := flags.String("id", "", "stable member id for this agent or gateway")
	advertise := flags.String("advertise-host", "127.0.0.1", "host gateways use to reach this agent's replicas")
	basePort := flags.Int("base-port", 0, "first published replica port on this agent")
	iceBasePort := flags.Int("ice-base-port", 0, "first UDP port published for WebRTC apps' ICE on --advertise-host (0: WebRTC apps refused)")
	slots := flags.Int("slots", 1, "CPU-only slots on this agent")
	slotGPUs := flags.String("slot-gpus", "", "GPU slots: per-slot GPU IDs, ';' between slots, ',' within a slot")
	gpuType := flags.String("gpu-type", "", "GPU type of this agent's slots, as apps request it (e.g. H100)")
	ttl := flags.Duration("ttl", 10*time.Second, "member lease")
	listen := flags.String("listen", "127.0.0.1:8080", "listen address")
	sessionGrants := flags.Bool("session-grants", false, "enable app-scoped session grants (WebSocket sessions and WebRTC admission) on the durable gateway")
	realtimeFront := flags.Bool("realtime", false, "durable-gateway: serve the /v1/realtime front door (ADR-151); needs --session-grants and a build with Plan 39 R4")
	turnControl := flags.String("turn-control-url", "", "gateway: WebRTC relay control API (with SEMA_TURN_CONTROL_TOKEN); needs --session-grants")
	allowedOrigins := flags.String("allowed-origins", "", "gateway: comma-separated browser origins (https://app.example.com) allowed besides the gateway's own")
	localOrganizations := flags.Bool("local-organizations", false, "enable the loopback-only organization API for local test identities")
	hostedOrganizations := flags.Bool("hosted-organizations", false, "enable OIDC organization sign-in behind a local HTTPS proxy")
	localRolloutApp := flags.String("local-rollout-app", "", "run the two-slot local CPU rollout worker for this organization app")
	artifactRoot := flags.String("artifact-root", "", "operator-owned artifact store for the local API or Docker rollout worker")
	sourceRoot := flags.String("source-root", "", "private persistent source upload directory; hosted mode also requires SEMA_BUILD_CONFIG")
	queue := flags.Duration("queue-timeout", 0, "durable-gateway: optional ceiling on any admission wait; 0 waits while capacity is coming, up to the client's deadline (ADR-090)")
	scaleReaction := flags.Duration("scale-reaction", 0, "durable-gateway: with no capacity coming, how long to let the controller start some before refusing (0: 3s)")
	admissionMode := flags.String("admission", "go", "durable-gateway: go | function (opt-in organization grants; attachment/resident admissions keep Go)")
	admissionTimeout := flags.Duration("admission-timeout", 0, "durable-gateway: safety bound on the whole admission wait (0: none)")
	readinessWait := flags.Duration("readiness-wait", 0, "durable-gateway: after SIGTERM, how long /readyz fails while sessions are still served, so a load balancer stops routing first (ADR-094)")
	serverTiming := flags.Bool("server-timing", false, "durable-gateway: answer each admitted session with a Server-Timing header of its setup stages (benchmarks and diagnosis; exposes internal hop timings)")
	admissionConcurrency := flags.Int("admission-concurrency", 0, "durable-gateway: admission calls run against the database at once (0: pool size minus 2; plan 25 D3)")
	admissionQueue := flags.Int("admission-queue", 0, "durable-gateway: admissions that may wait for a slot before new arrivals are refused as overloaded (0: 32 per concurrent call)")
	capacityWakeups := flags.Bool("capacity-wakeups", false, "durable-gateway: Plan25 per-app admission queue and PostgreSQL LISTEN/NOTIFY (qualify before enabling)")
	admissionLock := flags.Duration("admission-lock-timeout", 0, "durable-gateway: lock wait limit inside each admission transaction (0: 500ms; plan 25 D2)")
	admissionStatement := flags.Duration("admission-statement-timeout", 0, "durable-gateway: statement time limit inside each admission transaction (0: 2s; plan 25 D2)")
	workerPath := flags.String("worker-path", "dial", `durable-gateway: how it reaches prepared workers: "dial" connects to each worker's ingress port; "link" serves --worker-link-listen and uses the links workers open (ADR-120)`)
	workerLinkListen := flags.String("worker-link-listen", "", "durable-gateway with --worker-path=link: address workers dial for their links (for example :18444)")
	drainTimeout := flags.Duration("drain-timeout", 0, "durable-gateway: after the readiness wait, how long relayed sessions may continue while new ones are refused (ADR-094)")
	receiptPath := flags.String("container-receipt", "", "contained mode: provider receipt binding this container to one image and spec")
	cluster := flags.String("cluster", "", "controller: cluster name tagged on every provider allocation")
	network := flags.String("network", "", "controller: Docker network for allocation containers")
	agentBinary := flags.String("agent-binary", "", "controller: linux sema-app mounted into allocation containers")
	workDir := flags.String("work-dir", "", "controller: per-allocation receipt directory")
	agentTTL := flags.Duration("agent-ttl", 10*time.Second, "controller: lease of allocated agents")
	idleAfter := flags.Duration("idle-after", time.Minute, "controller: ready-and-empty time before a replica may be scaled away")
	retireCooldown := flags.Duration("retire-cooldown", 2*time.Minute, "controller: time after an app's last scale-up before idle surplus is retired")
	providerKind := flags.String("provider", "docker", "controller: docker | exec | local | ec2 (local and ec2 run prepared organization revisions)")
	providerCatalog := flags.String("provider-catalog", "", "controller: credential-free JSON worker profile catalog")
	providerProfile := flags.String("provider-profile", "", "controller: exact worker profile selected from the catalog")
	providerCommand := flags.String("provider-command", "", "controller: exec provider program and args, space separated (no secrets)")
	maxAllocations := flags.Int("max-allocations", 4, "controller: cluster-wide allocation cap (budget bound)")
	leaderID := flags.String("leader-id", "", "controller: this host's name for the active/standby lease; with two controllers sharing --id, only the leader acts (empty: no lease)")
	provisionGrace := flags.Duration("worker-provision-grace", -1, "controller: boot and enrollment time before the app's startup timeout begins (negative: provider default, 0 for docker, 2m for local, 10m otherwise)")
	instanceCost := flags.Int64("instance-hourly-cost-micros", 0, "controller: hourly price of one allocation, in micro-units, recorded for organization cost limits")
	gpuCost := flags.Int64("gpu-hourly-cost-micros", 0, "controller: hourly price of one GPU, in micro-units, recorded for organization cost limits")
	controlURL := flags.String("control-url", "", "remote agent: control-plane API URL (token from SEMA_AGENT_TOKEN; no database access)")
	clickhouseURL := flags.String("clickhouse-url", "", "controller and api: ClickHouse HTTP endpoint for console events and charts (credentials from SEMA_CLICKHOUSE_USER/PASSWORD; empty: the controller only prunes the outbox and the API serves no charts)")
	clickhouseDB := flags.String("clickhouse-database", "analytics", "controller and api: ClickHouse database for console events")
	metricsListen := flags.String("metrics-listen", "", "serve Prometheus metrics on this loopback or private IP:port (off when empty)")
	refusalDemand := flags.Bool("refusal-demand", false, "durable-gateway and controller: count recently refused admissions as scaler demand (needs migration 0125 and the same setting on both roles)")
	refusalHalfLife := flags.Duration("refusal-half-life", 0, "durable-gateway and controller: half-life of the refusal demand score (0: 1m; use the same value on both roles)")
	refusalMaxStep := flags.Int("refusal-max-step", 0, "controller: most replicas refusals alone may add to one app (0: 2)")
	catalogWarmTiers := flags.String("catalog-warm-tiers", "", "controller: comma-separated catalog serving tiers (preview, tuned) whose live paid models get --catalog-min-warm and --catalog-headroom-percent (empty: none)")
	catalogMinWarm := flags.Int("catalog-min-warm", 0, "controller: warm floor for catalog models in --catalog-warm-tiers")
	catalogHeadroom := flags.Int("catalog-headroom-percent", 0, "controller: spare capacity above held sessions for catalog models in --catalog-warm-tiers, 0-100")
	shortWait := flags.Duration("short-wait", 0, "durable-gateway: wait at most this long for capacity that is coming, and refuse at once when the next replica is not expected within it (0: wait while capacity is coming, ADR-090)")
	failoverRide := flags.Duration("failover-ride", 0, "durable-gateway: hold and retry admissions through a database failover for up to this long within the client's deadline (0: refuse at once)")
	var slotLimits slotLimitFlags
	slotLimits.register(flags)
	if err := flags.Parse(args); err != nil {
		return err
	}
	demand := appdir.DemandPolicy{RefusalDemand: *refusalDemand, RefusalHalfLife: *refusalHalfLife, RefusalMaxStep: *refusalMaxStep,
		CatalogTiers: splitOrigins(*catalogWarmTiers), CatalogMinWarm: *catalogMinWarm, CatalogHeadroomPercent: *catalogHeadroom}
	if err := validateDemandPolicy(demand, *shortWait, *failoverRide); err != nil {
		return err
	}
	if *metricsListen != "" && command == "migrate" {
		return errors.New("--metrics-listen does not apply to migrate")
	}
	registry := metrics.NewRegistry()
	_, stopMetrics, err := serveProcessMetrics(*metricsListen, registry)
	if err != nil {
		return err
	}
	defer func() {
		if err := stopMetrics(); err != nil {
			slog.Warn("metrics server did not stop cleanly", "error", err)
		}
	}()
	// gatewayMetrics is the registry the role's own metrics join; nil when metrics are off.
	var gatewayMetrics prometheus.Registerer
	if *metricsListen != "" {
		gatewayMetrics = registry
	}
	if *hostedOrganizations && (command != "api" || *localOrganizations || !isLoopbackListen(*listen)) {
		return errors.New("hosted organizations require api, a numeric loopback listener behind HTTPS, and local organizations disabled")
	}
	if *localRolloutApp != "" && (command != "agent" || *controlURL != "" || *receiptPath != "" ||
		*slotGPUs != "" || *gpuType != "" || *slots != 2 || !net.ParseIP(*advertise).IsLoopback()) {
		return errors.New("local rollout requires a local Docker agent with two CPU slots and a loopback address")
	}
	var artifacts *appartifact.LocalStore
	if *sourceRoot != "" && (command != "api" || (!*localOrganizations && !*hostedOrganizations) || (*hostedOrganizations && os.Getenv("SEMA_BUILD_CONFIG") == "")) {
		return errors.New("--source-root requires an organization API and explicit SEMA_BUILD_CONFIG in hosted mode")
	}
	if *artifactRoot != "" {
		if *localRolloutApp == "" && (command != "api" || !*localOrganizations) {
			return errors.New("--artifact-root requires a local organization API or --local-rollout-app")
		}
		var err error
		artifacts, err = appartifact.OpenLocal(*artifactRoot)
		if err != nil {
			return err
		}
	}
	if command == "agent" && *controlURL != "" {
		// ADR-060: a remote agent holds only its own agent token, never a database credential.
		client, err := appapi.NewAgentClient(*controlURL, os.Getenv("SEMA_AGENT_TOKEN"))
		if err != nil {
			return err
		}
		agentMetrics, err := newAgentMetrics(gatewayMetrics)
		if err != nil {
			return err
		}
		return runAgentCommand(client, nil, *id, *advertise, *receiptPath, *basePort, *iceBasePort, *slots, *slotGPUs, *gpuType, *ttl, nil, agentMetrics, slotLimits)
	}
	dsn := os.Getenv("SEMA_APP_DSN")
	if dsn == "" {
		return errors.New("SEMA_APP_DSN is required in the process environment")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	store, err := appdir.Open(ctx, dsn)
	if err != nil {
		return err
	}
	defer store.Close()
	// Every role sweeps and renews with the same database-outage grace (hardening 2026-12-17).
	outageGrace, err := appdir.MemberOutageGraceFromEnv(os.Getenv)
	if err != nil {
		return err
	}
	store.SetMemberOutageGrace(outageGrace)
	// The crash-loop guard's bound (ADR-144); the API and controller must read the same values.
	startGuard, err := appdir.StartGuardPolicyFromEnv(os.Getenv)
	if err != nil {
		return err
	}
	store.SetStartGuardPolicy(startGuard)
	if catalog := os.Getenv("SEMA_ARTIFACT_PLACEMENT_CATALOG"); catalog != "" {
		// The image CUDA preflight's driver facts (ADR-145); off unless a profile declares one.
		facts, err := placementCUDAFacts(catalog)
		if err != nil {
			return err
		}
		if err := store.SetPlacementCUDA(facts); err != nil {
			return err
		}
	}
	var secret []byte
	if raw := os.Getenv("SEMA_APP_SECRET_KEY"); raw != "" {
		if secret, err = appsecret.Key(raw); err != nil {
			return err
		}
	}
	switch command {
	case "migrate":
		return store.Migrate(ctx, strings.Split(*migrations, ",")...)
	case "api":
		series, err := consoleSeries(*clickhouseURL, *clickhouseDB, os.Getenv)
		if err != nil {
			return err
		}
		return runAPI(ctx, store, *listen, secret, *localOrganizations, *hostedOrganizations, artifacts, series, *sourceRoot)
	}
	if command == "agent" {
		agentMetrics, err := newAgentMetrics(gatewayMetrics)
		if err != nil {
			return err
		}
		if *localRolloutApp != "" {
			dir := appdir.LocalRolloutDirectory{Store: store, App: *localRolloutApp}
			return runAgentCommand(dir, nil, "local-rollout-"+*localRolloutApp, *advertise, "", *basePort, *iceBasePort, *slots, "", "", *ttl, artifacts, agentMetrics, slotLimits)
		}
		return runAgentCommand(store, secret, *id, *advertise, *receiptPath, *basePort, *iceBasePort, *slots, *slotGPUs, *gpuType, *ttl, nil, agentMetrics, slotLimits)
	}
	if *id == "" || *ttl < time.Second {
		return errors.New("--id and a lease of at least 1s are required")
	}
	if command == "controller" {
		adapters := controllerProviderAdapters(dockerprov.Config{
			Network: *network, ControlURL: *controlURL, AgentBinary: *agentBinary, WorkDir: *workDir, AgentTTL: *agentTTL,
		}, strings.Fields(*providerCommand), store)
		if *instanceCost < 0 || *gpuCost < 0 {
			return errors.New("controller prices must not be negative")
		}
		pricing := appdir.Pricing{InstanceMicrosPerHour: *instanceCost, GPUMicrosPerHour: *gpuCost}
		factory := adapters[*providerKind].Legacy
		if *providerCatalog != "" || *providerProfile != "" {
			if *providerCatalog == "" || *providerProfile == "" {
				return errors.New("--provider-catalog and --provider-profile must be set together")
			}
			var requestedProvider string
			var pricingFlags bool
			flags.Visit(func(flag *flag.Flag) {
				switch flag.Name {
				case "provider":
					requestedProvider = *providerKind
				case "instance-hourly-cost-micros", "gpu-hourly-cost-micros":
					pricingFlags = true
				}
			})
			if pricingFlags {
				return errors.New("set prices in the selected provider profile")
			}
			placements, err := readProviderPlacements(*providerCatalog, strings.Split(*providerProfile, ","), requestedProvider, adapters)
			if err != nil {
				return err
			}
			if needsFleetController(placements) {
				if *retireCooldown <= 0 {
					return errors.New("--retire-cooldown must be positive")
				}
				var fleetMetrics *appdir.ControllerMetrics
				if gatewayMetrics != nil {
					if fleetMetrics, err = appdir.NewControllerMetrics(registry); err != nil {
						return err
					}
				}
				shipper, err := eventShipper(store, *clickhouseURL, *clickhouseDB, os.Getenv)
				if err != nil {
					return err
				}
				go shipper.Run(ctx)
				go runCostBudgets(ctx, store)
				go runComputeMeter(ctx, store)
				go runHealthSummary(ctx, store)
				return asLeader(ctx, store, *leaderID, *cluster, *ttl, func(ctx context.Context) error {
					return runFleetController(ctx, store, placements, *id, *cluster, *ttl, *maxAllocations,
						scaleTiming{idleAfter: *idleAfter, retireCooldown: *retireCooldown, provisionGrace: *provisionGrace, demand: demand}, fleetMetrics)
				})
			}
			factory, pricing = placements[0].factory, placements[0].pricing
		}
		if factory == nil {
			return errors.New("unknown controller provider")
		}
		provider, err := factory()
		if err != nil {
			return err
		}
		if prepared, ok := provider.(appdir.PreparedRevisionProvider); ok {
			caps := prepared.PreparedWorkerCapabilities()
			slog.Info("prepared worker profile", "cluster", *cluster, "profile", *providerProfile, "capabilities", caps)
		}
		var controllerMetrics *appdir.ControllerMetrics
		if gatewayMetrics != nil {
			if controllerMetrics, err = appdir.NewControllerMetrics(registry); err != nil {
				return err
			}
		}
		grace := workerProvisionGrace(provider, *provisionGrace)
		slog.Info("worker provision grace", "cluster", *cluster, "grace", grace)
		if *retireCooldown <= 0 {
			return errors.New("--retire-cooldown must be positive")
		}
		shipper, err := eventShipper(store, *clickhouseURL, *clickhouseDB, os.Getenv)
		if err != nil {
			return err
		}
		// Every controller ships; a batch two of them send is folded by event ID (ADR-101).
		go shipper.Run(ctx)
		go runCostBudgets(ctx, store)
		go runComputeMeter(ctx, store)
		go runHealthSummary(ctx, store)
		return asLeader(ctx, store, *leaderID, *cluster, *ttl, func(ctx context.Context) error {
			return runController(ctx, store, provider, *id, *cluster, *ttl, scaleTiming{idleAfter: *idleAfter, retireCooldown: *retireCooldown, provisionGrace: grace, demand: demand},
				*maxAllocations, pricing, controllerMetrics)
		})
	}
	relays, err := gatewayRelays(*turnControl, os.Getenv)
	if err != nil {
		return err
	}
	if len(relays) > 0 && !*sessionGrants {
		return errors.New("--turn-control-url needs --session-grants")
	}
	if *realtimeFront && !*sessionGrants {
		return errors.New("--realtime needs --session-grants")
	}
	drain := drainBounds{readinessWait: *readinessWait, drain: *drainTimeout}
	if err := drain.validate(); err != nil {
		return err
	}
	links := workerPathConfig{mode: *workerPath, listen: *workerLinkListen}
	if err := links.validate(); err != nil {
		return err
	}
	if *admissionConcurrency < 0 || *admissionQueue < 0 || *admissionLock < 0 || *admissionStatement < 0 ||
		(*admissionLock > 0 && *admissionStatement > 0 && *admissionLock > *admissionStatement) {
		return errors.New("admission limits must not be negative, and the lock limit must not exceed the statement limit")
	}
	if err := store.SetAdmissionMode(*admissionMode); err != nil {
		return err
	}
	store.SetAdmissionTimeouts(appdir.AdmissionTimeouts{Lock: *admissionLock, Statement: *admissionStatement})
	return runDurableGateway(ctx, store, *id, *listen, *ttl, admissionBounds{queue: *queue, scaleReaction: *scaleReaction, admission: *admissionTimeout, concurrency: *admissionConcurrency, waiting: *admissionQueue, capacityWakeups: *capacityWakeups,
		refusalDemand: *refusalDemand, refusalHalfLife: *refusalHalfLife, shortWait: *shortWait, failoverRide: *failoverRide}, drain, *sessionGrants, *serverTiming, splitOrigins(*allowedOrigins), relays, gatewayMetrics, links, *realtimeFront)
}

type slotPlan struct {
	slot appdir.Slot
	gpus []string
}

// slotLayout turns operator flags into slots: either N CPU slots, or one slot per GPU set.
func slotLayout(cpu int, gpus, gpuType string) ([]slotPlan, error) {
	if gpus == "" {
		if cpu < 1 || gpuType != "" {
			return nil, errors.New("agent: --slots must be at least 1; --gpu-type needs --slot-gpus")
		}
		return make([]slotPlan, cpu), nil
	}
	if gpuType == "" {
		return nil, errors.New("agent: --slot-gpus needs --gpu-type")
	}
	seen := map[string]bool{}
	var out []slotPlan
	for _, group := range strings.Split(gpus, ";") {
		ids := strings.Split(group, ",")
		for _, id := range ids {
			if id == "" || seen[id] || strings.ContainsAny(id, "=\r\n\x00 ") {
				return nil, errors.New("agent: invalid or shared GPU id in --slot-gpus")
			}
			seen[id] = true
		}
		out = append(out, slotPlan{slot: appdir.Slot{GPUType: gpuType, GPUCount: len(ids)}, gpus: ids})
	}
	return out, nil
}

// runAgentCommand runs a local (database) or remote (agent API) agent with the same loop.
func runAgentCommand(dir appdir.AgentDirectory, secret []byte, id, advertise, receiptPath string, basePort, iceBasePort, slots int, slotGPUs, gpuType string, ttl time.Duration, artifacts *appartifact.LocalStore, agentMetrics *appdir.AgentMetrics, slotLimits slotLimitFlags) error {
	if id == "" || ttl < time.Second {
		return errors.New("--id and a lease of at least 1s are required")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	layout, err := slotLayout(slots, slotGPUs, gpuType)
	if err != nil {
		return err
	}
	if receiptPath != "" {
		return runContainedAgent(ctx, dir, id, advertise, receiptPath, layout, ttl)
	}
	limits, err := agentSlotLimits(ctx, slotLimits, layout)
	if err != nil {
		return fmt.Errorf("agent container limits: %w", err)
	}
	return runAgent(ctx, dir, secret, id, advertise, agentPorts{base: basePort, iceBase: iceBasePort}, false, layout, ttl, artifacts, agentMetrics, limits, nil, nil, nil, "")
}

type remoteRuntimeSecrets interface {
	RuntimeSecrets(context.Context, appdir.Member, string) ([]appsecret.RuntimeSecret, error)
}

// agentPorts are an agent's operator-owned ports. Replica slots publish from base. claim, when
// nonzero, is the single address gateways dial instead, such as a prepared worker's mutual TLS
// ingress. iceBase, when nonzero, is the first worker UDP port published for WebRTC apps' ICE.
type agentPorts struct {
	base, claim, iceBase int
}

// iceBinding returns the ICE publication of slot for a WebRTC app that declares an ICE port.
func (p agentPorts) iceBinding(spec appspec.Spec, advertise string, slot int) (*agent.ICEBinding, error) {
	if spec.WebRTC == nil {
		return nil, nil
	}
	if p.iceBase == 0 {
		return nil, errors.New("agent: WebRTC apps need an ICE UDP port range (--ice-base-port)")
	}
	return &agent.ICEBinding{AdvertisedAddress: advertise, HostUDPPort: p.iceBase + slot}, nil
}

// runAgent publishes replica slots from ports.base.
// isolateEgress confines each exact replica to its own internal network (prepared workers).
func runAgent(ctx context.Context, dir appdir.AgentDirectory, secret []byte, id, advertise string, ports agentPorts, isolateEgress bool,
	layout []slotPlan, ttl time.Duration, artifacts *appartifact.LocalStore, agentMetrics *appdir.AgentMetrics, limits agent.ContainerLimits,
	placementAuth agent.PlacementRegistryAuth, serving *appdir.ServingSet, prefetch *agent.ImagePrefetch, cacheRoot string,
) error {
	basePort, claimPort := ports.base, ports.claim
	if basePort < 1 || basePort+len(layout)-1 > 65535 {
		return errors.New("agent: --base-port range out of bounds")
	}
	if ports.iceBase != 0 && (ports.iceBase < 1 || ports.iceBase+len(layout)-1 > 65535) {
		return errors.New("agent: --ice-base-port range out of bounds")
	}
	slots := make([]appdir.Slot, len(layout))
	for i, plan := range layout {
		slots[i] = plan.slot
	}
	labels := map[string]string{"semaphore.agent": id}
	outageGrace, err := appdir.MemberOutageGraceFromEnv(os.Getenv)
	if err != nil {
		return err
	}
	cfg := appdir.AgentConfig{
		Directory: dir, ID: id, Address: advertise, TTL: ttl, OutageGrace: outageGrace, Slots: slots, Metrics: agentMetrics, Serving: serving,
		SlotPort: func(slot int) int {
			if claimPort != 0 {
				return claimPort
			}
			return basePort + slot
		},
		SlotICEPort: func(slot int) int {
			if ports.iceBase == 0 {
				return 0
			}
			return ports.iceBase + slot
		},
		Pull: agentPullWith(secret, placementAuth, prefetch, agent.PullWithAuth),
		NewReplica: func(_ context.Context, slot int, spec appspec.Spec) (appcontrol.ManagedReplica, error) {
			ice, err := ports.iceBinding(spec, advertise, slot)
			if err != nil {
				return nil, err
			}
			return agent.NewAppReplica(spec, agent.AppReplicaOptions{HostPort: basePort + slot, GPUs: layout[slot].gpus, Labels: labels, BaselineWaitS: 60, ICE: ice, Limits: limits})
		},
		NewExactReplica: func(start context.Context, slot int, organization string, spec appspec.Spec, image appspec.ResolvedImage, secrets appsecret.RuntimeSecretLoader) (appcontrol.ManagedReplica, error) {
			ice, err := ports.iceBinding(spec, advertise, slot)
			if err != nil {
				return nil, err
			}
			opts := agent.AppReplicaOptions{HostPort: basePort + slot, GPUs: layout[slot].gpus, Labels: labels, BaselineWaitS: 60, ResolvedImage: &image, ArtifactStore: artifacts, Organization: organization, LoadSecrets: secrets, IsolateEgress: isolateEgress, ICE: ice, Limits: limits}
			return agent.NewAppReplica(spec, withStartupCache(start, dir, cacheRoot, opts))
		},
		Reap: func(ctx context.Context) (int, error) {
			return agent.ReapLabelled(ctx, "docker", "semaphore.agent", id)
		},
		Logs: func(ctx context.Context, replica appcontrol.ManagedReplica) (string, error) {
			if r, ok := replica.(interface {
				Logs(context.Context) (string, error)
			}); ok {
				return r.Logs(ctx)
			}
			return "", errors.New("replica has no logs")
		},
		Follow:     followReplicaOutput,
		SampleGPUs: sampleHostGPUs,
	}
	if local, ok := dir.(appdir.LocalRolloutDirectory); ok {
		reapContainers := cfg.Reap
		cfg.Reap = func(ctx context.Context) (int, error) {
			count, err := reapContainers(ctx)
			if err == nil {
				err = agent.ReapSecretVolumes(ctx, "docker", "semaphore.agent", id)
			}
			return count, err
		}
		if raw := os.Getenv("SEMA_APP_LOCAL_ORG_SECRET_KEY"); raw != "" {
			key, err := appsecret.Key(raw)
			if err != nil {
				return err
			}
			defer clear(key)
			cfg.LoadRuntimeSecrets = func(ctx context.Context, member appdir.Member, replica string) ([]appsecret.RuntimeSecret, error) {
				return local.LoadReplicaRuntimeSecrets(ctx, member, replica, key)
			}
		}
	}
	if source, ok := dir.(remoteRuntimeSecrets); ok {
		// A prepared worker receives pinned versions from the control plane per start.
		reapContainers := cfg.Reap
		cfg.Reap = func(ctx context.Context) (int, error) {
			count, err := reapContainers(ctx)
			if err == nil {
				err = agent.ReapSecretVolumes(ctx, "docker", "semaphore.agent", id)
			}
			return count, err
		}
		cfg.LoadRuntimeSecrets = source.RuntimeSecrets
	}
	if isolateEgress {
		// Networks are removed only after their labelled containers are gone.
		reapContainers := cfg.Reap
		cfg.Reap = func(ctx context.Context) (int, error) {
			count, err := reapContainers(ctx)
			if err == nil {
				err = agent.ReapEgressNetworks(ctx, "docker", "semaphore.agent", id)
			}
			return count, err
		}
	}
	for {
		err := appdir.RunAgent(ctx, cfg)
		// A stop that cuts a join or the orphan reap short has started nothing: a clean stop.
		// Errors from closing a running agent's replicas are not ErrUnavailable and still surface.
		if ctx.Err() != nil && errors.Is(err, appdir.ErrUnavailable) {
			return nil
		}
		// A refused enrollment credential needs a fresh enrollment, not another join.
		if ctx.Err() != nil || errors.Is(err, appdir.ErrUnauthorized) ||
			(!errors.Is(err, appdir.ErrFenced) && !errors.Is(err, appdir.ErrUnavailable)) {
			return err
		}
		slog.Warn("agent fenced or directory unavailable; rejoining with a new epoch", "agent", id, "error", err)
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(time.Second):
		}
	}
}

// runContainedAgent runs inside a container a provider allocated for one app version (no
// Docker access, e.g. a GPU sandbox). It claims only that exact version and supervises the
// model as a local process with the same restart and GPU-baseline release. The provider's
// container lifetime is the reap boundary, so there is nothing to reap from inside.
func runContainedAgent(ctx context.Context, dir appdir.AgentDirectory, id, advertise, receiptPath string, layout []slotPlan, ttl time.Duration) error {
	receipt, err := agent.LoadContainerReceipt(receiptPath)
	if err != nil {
		return err
	}
	if len(layout) != 1 || receipt.SpecSHA256 == "" {
		return errors.New("contained agent: exactly one slot and a receipt with spec_sha256")
	}
	slot := layout[0].slot
	slot.SpecSHA256 = receipt.SpecSHA256
	outageGrace, err := appdir.MemberOutageGraceFromEnv(os.Getenv)
	if err != nil {
		return err
	}
	cfg := appdir.AgentConfig{
		Directory: dir, ID: id, Address: advertise, TTL: ttl, OutageGrace: outageGrace, Slots: []appdir.Slot{slot},
		SlotPort: func(int) int { return 0 }, // the spec's own port inside this container
		NewReplica: func(_ context.Context, _ int, spec appspec.Spec) (appcontrol.ManagedReplica, error) {
			return agent.NewContainedFleetReplica(spec, receipt, layout[0].gpus, nil)
		},
		Reap: func(context.Context) (int, error) { return 0, nil },
	}
	for {
		err := appdir.RunAgent(ctx, cfg)
		if ctx.Err() != nil || (!errors.Is(err, appdir.ErrFenced) && !errors.Is(err, appdir.ErrUnavailable)) {
			return err
		}
		slog.Warn("contained agent fenced or directory unavailable; rejoining", "agent", id, "error", err)
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(time.Second):
		}
	}
}

// runController owns provider allocations for one cluster and scales them to session demand
// (ADR-059, ADR-061). A lost lease rejoins as a new controller epoch, resuming from the ledger.
// scaleTiming is the controller's scale-down and worker start timing.
type scaleTiming struct {
	idleAfter, retireCooldown, provisionGrace time.Duration
	// demand is the scaler's optional demand policy (hardening 2026-12-17).
	demand appdir.DemandPolicy
}

// asLeader runs a controller directly, or, with a leader id, only while this host holds the
// cluster's active/standby lease (hardening E13). Both controllers share one member id, so a
// takeover's join fences the old incarnation.
func asLeader(ctx context.Context, store *appdir.Store, leaderID, cluster string, ttl time.Duration, run func(context.Context) error) error {
	if leaderID == "" {
		return run(ctx)
	}
	err := appdir.HoldLeadership(ctx, store, "controller:"+cluster, leaderID, ttl, slog.Default(), run)
	if ctx.Err() != nil {
		return nil
	}
	return err
}

func runController(ctx context.Context, store *appdir.Store, provider appdir.Provider, id, cluster string, ttl time.Duration, timing scaleTiming,
	maxAllocations int, pricing appdir.Pricing, controllerMetrics *appdir.ControllerMetrics,
) error {
	for {
		alloc, err := appdir.NewAllocator(ctx, appdir.AllocatorConfig{
			Store: store, Provider: provider, Cluster: cluster, ID: id, TTL: ttl, CallTimeout: time.Minute, AbsentGrace: 30 * time.Second,
			CreateWindow: workerProvisionGrace(provider, timing.provisionGrace),
			Pricing:      pricing,
		})
		if err == nil {
			slog.Info("controller joined", "cluster", cluster, "epoch", alloc.Member().Epoch)
			err = appdir.RunScaler(ctx, appdir.ScalerConfig{
				Allocator: alloc, Tick: time.Second, IdleAfter: timing.idleAfter, ProvisionGrace: timing.provisionGrace,
				MaxAllocations: maxAllocations, Metrics: controllerMetrics, RetireCooldown: timing.retireCooldown,
				Demand: timing.demand,
			})
		}
		if ctx.Err() != nil {
			return nil
		}
		slog.Warn("controller lease lost or directory unavailable; rejoining", "error", err)
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(time.Second):
		}
	}
}

// runFleetController runs one controller over several catalog placements (ADR-106). Each
// placement is its own cluster, "<cluster>-<profile>", with its own lease and cap; customers never
// choose among them. A lost lease rejoins every placement as a new controller epoch.
func runFleetController(ctx context.Context, store *appdir.Store, selected []catalogPlacement, id, cluster string, ttl time.Duration,
	defaultMax int, timing scaleTiming, metrics *appdir.ControllerMetrics,
) error {
	providers := make([]appdir.Provider, len(selected))
	clusters := make([]string, len(selected))
	for i, p := range selected {
		provider, err := p.factory()
		if err != nil {
			return fmt.Errorf("placement %s: %w", p.name, err)
		}
		if _, ok := provider.(appdir.PreparedRevisionProvider); !ok {
			return fmt.Errorf("placement %s does not run prepared revisions", p.name)
		}
		providers[i], clusters[i] = provider, cluster+"-"+p.name
	}
	stores, err := placementArtifactStores(selected, platformArtifactStore)
	if err != nil {
		return err
	}
	for _, bundle := range stores {
		if err := bundle.Source.UseQuota(store); err != nil {
			return err
		}
		if err := bundle.Target.UseQuota(store); err != nil {
			return err
		}
	}
	for {
		placements := make([]appdir.Placement, 0, len(selected))
		var err error
		for i, p := range selected {
			var alloc *appdir.Allocator
			alloc, err = appdir.NewAllocator(ctx, appdir.AllocatorConfig{
				Store: store, Provider: providers[i], Cluster: clusters[i], ID: id + "-" + p.name, TTL: ttl,
				CallTimeout: time.Minute, AbsentGrace: 30 * time.Second, Pricing: p.pricing, Fleet: clusters,
				CreateWindow: workerProvisionGrace(providers[i], timing.provisionGrace),
				Placement:    p.name,
				Driver:       appdir.PlacementDriver{DriverMax: p.cuda.driverMax, ForwardCompatibleMajor: p.cuda.forward},
			})
			if err != nil {
				break
			}
			limit := p.maxAllocations
			if limit == 0 {
				limit = defaultMax
			}
			placement := appdir.Placement{Name: p.name, Allocator: alloc, MaxAllocations: limit}
			if observer, ok := providers[i].(provisioning.Observer); ok {
				profiled, ok := providers[i].(appdir.ProfiledProvider)
				if !ok {
					return errors.New("operated provider requires launch identity")
				}
				profile, location := profiled.LaunchProfile()
				placement.Supply, err = provisioning.NewMonitor(provisioning.Scope{Provider: providerName(providers[i], p.provider), Profile: profile, Placement: location, Epoch: alloc.Member().Epoch}, observer)
				if err != nil {
					return err
				}
			}
			if store, ok := stores[p.name]; ok {
				placement.Provider, placement.Artifacts = store.Provider, store
			}
			placements = append(placements, placement)
		}
		var fleet *appdir.Fleet
		if err == nil {
			fleet, err = appdir.NewFleet(placements)
		}
		if err == nil {
			// Each placement's allocator is its own directory member; its epoch proves a restart
			// rejoined rather than resumed (the single-cluster join line already carries it).
			epochs := make([]int64, len(placements))
			for i, pl := range placements {
				epochs[i] = int64(pl.Allocator.Member().Epoch)
			}
			slog.Info("fleet controller joined", "placements", len(placements), "clusters", clusters, "epochs", epochs)
			err = appdir.RunFleet(ctx, fleet, appdir.ScalerConfig{
				Tick: time.Second, IdleAfter: timing.idleAfter, RetireCooldown: timing.retireCooldown,
				ProvisionGrace: workerProvisionGrace(providers[0], timing.provisionGrace), Metrics: metrics,
				Demand: timing.demand,
			})
		}
		if ctx.Err() != nil {
			return nil
		}
		slog.Warn("fleet controller lease lost or directory unavailable; rejoining", "error", err)
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(time.Second):
		}
	}
}

func runAPI(ctx context.Context, store *appdir.Store, listen string, secret []byte, localOrganizations, hostedOrganizations bool, artifacts *appartifact.LocalStore, series appapi.SeriesReader, sourceRoot string) error {
	server, err := appapi.New(store, os.Getenv("SEMA_APP_ADMIN_TOKEN"), secret, slog.Default())
	if err != nil {
		return err
	}
	if series != nil {
		server.EnableConsoleSeries(series)
	}
	if localOrganizations {
		if !isLoopbackListen(listen) {
			return errors.New("local organizations require a numeric loopback listen address")
		}
		key, err := appsecret.Key(os.Getenv("SEMA_APP_LOCAL_ORG_SECRET_KEY"))
		if err != nil {
			return errors.New("SEMA_APP_LOCAL_ORG_SECRET_KEY must contain a separate 32-byte hex key")
		}
		if err := server.EnableLocalOrganizations(key); err != nil {
			return err
		}
		if err := server.EnableLocalManagedDeployments(); err != nil {
			return err
		}
		if sourceRoot != "" {
			if err := server.EnableLocalBuildSourceUploads(sourceRoot); err != nil {
				return err
			}
		}
	}
	if hostedOrganizations {
		key, err := appsecret.Key(os.Getenv("SEMA_APP_ORG_SECRET_KEY"))
		if err != nil {
			return errors.New("SEMA_APP_ORG_SECRET_KEY must contain a separate 32-byte hex key")
		}
		cfg := appapi.OIDCConfig{
			Issuer: os.Getenv("SEMA_OIDC_ISSUER"), ClientID: os.Getenv("SEMA_OIDC_CLIENT_ID"),
			ClientSecret: os.Getenv("SEMA_OIDC_CLIENT_SECRET"), Origin: os.Getenv("SEMA_PUBLIC_ORIGIN"),
		}
		if raw := os.Getenv("SEMA_OIDC_CONNECTIONS"); raw != "" {
			if err := json.Unmarshal([]byte(raw), &cfg.Connections); err != nil || cfg.Connections == nil {
				return errors.New(`SEMA_OIDC_CONNECTIONS must be a JSON object such as {"google":"google-oauth2","github":"github","email":"email"}`)
			}
		}
		if raw := os.Getenv("SEMA_OIDC_PILOT_SUBJECTS"); raw != "" {
			if err := json.Unmarshal([]byte(raw), &cfg.PilotSubjects); err != nil || cfg.PilotSubjects == nil {
				return errors.New("SEMA_OIDC_PILOT_SUBJECTS must be a JSON array of provider subjects")
			}
		}
		switch os.Getenv("SEMA_OIDC_OPEN_SIGNUP") {
		case "", "false":
		case "true":
			cfg.OpenSignup = true
		default:
			return errors.New("SEMA_OIDC_OPEN_SIGNUP must be true or false")
		}
		if err := server.EnableHostedOrganizations(ctx, cfg, key); err != nil {
			return err
		}
		if sealer, err := orgSecretKMSSealer(key); err != nil {
			return err
		} else if sealer != nil {
			if err := server.UseOrgSecretSealer(sealer); err != nil {
				return err
			}
		}
		if bucket := os.Getenv("SEMA_ARTIFACT_S3_BUCKET"); bucket != "" {
			objects, err := hostedArtifactStore(bucket)
			if err != nil {
				return err
			}
			if err := server.EnableHostedArtifactUploads(objects); err != nil {
				return err
			}
			if catalog := os.Getenv("SEMA_ARTIFACT_PLACEMENT_CATALOG"); catalog != "" {
				// Workers on a placement with its own store get grants from it (ADR-112).
				stores, err := apiPlacementArtifactStores(catalog)
				if err != nil {
					return err
				}
				if err := server.EnablePlacementArtifactStores(stores); err != nil {
					return err
				}
			}
			verifier, err := workerVerifiers(listen, os.Getenv)
			if err != nil {
				return err
			}
			if verifier != nil {
				authority, err := workerIngressAuthority()
				if err != nil {
					return err
				}
				if err := server.EnableWorkerIngress(authority); err != nil {
					return err
				}
				if err := server.EnableWorkerEnrollment(verifier); err != nil {
					return err
				}
			}
		}
	}
	hostVerifier, err := nebiusHostVerifier(os.Getenv)
	if err != nil {
		return err
	}
	if hostVerifier != nil {
		authority, err := workerIngressAuthority()
		if err != nil {
			return err
		}
		if err := server.EnableWorkerIngress(authority); err != nil {
			return err
		}
		if err := server.EnableHostEnrollment(hostVerifier); err != nil {
			return err
		}
	}
	if err := enableModelAPIs(ctx, server, store, os.Getenv); err != nil {
		return err
	}
	if err := enableRealtimePlayground(server, store, os.Getenv); err != nil {
		return err
	}
	if err := enableConsoleFunnel(server, os.Getenv); err != nil {
		return err
	}
	if artifacts != nil {
		if err := server.EnableLocalArtifactUploads(artifacts); err != nil {
			return err
		}
	}
	if raw := os.Getenv("SEMA_WORKER_LINK_GATEWAYS"); raw != "" {
		if err := server.EnableWorkerLinkGateways(splitGateways(raw)); err != nil {
			return fmt.Errorf("SEMA_WORKER_LINK_GATEWAYS: %w", err)
		}
	}
	// The platform-run registry and its push credentials (ADR-118), when configured.
	if issuer, layout, err := registryPushConfig(os.Getenv); err != nil {
		return err
	} else if issuer != nil {
		if err := server.EnableRegistryPush(issuer, layout); err != nil {
			return err
		}
	}
	if os.Getenv("SEMA_BUILD_CONFIG") != "" {
		if hostedOrganizations {
			if err := server.EnableHostedManagedBuilds(sourceRoot); err != nil {
				return err
			}
		}
		closeBuilds, err := startBuildService(ctx, server, store, os.Getenv("SEMA_BUILD_CONFIG"))
		if err != nil {
			return err
		}
		defer closeBuilds()
	}
	if raw := os.Getenv("SEMA_PUBLIC_ARTIFACT_HOSTS"); raw != "" {
		importer, err := appartifact.NewPublicImporter(strings.Split(raw, ","), 90*time.Minute)
		if err != nil {
			return errors.New("SEMA_PUBLIC_ARTIFACT_HOSTS must list exact lowercase HTTPS source/CDN hostnames")
		}
		if err := server.EnablePublicArtifactImports(importer); err != nil {
			return err
		}
		workerContext, stopImports := context.WithCancel(ctx)
		importsStopped := make(chan struct{})
		go func() { defer close(importsStopped); server.RunArtifactImports(workerContext) }()
		defer func() { stopImports(); <-importsStopped }()
	}
	// Weights for every active or desired revision are prepared here, with no operator step.
	// A preparer that cannot start must not take the API down with it: it logs and stays off.
	if root := os.Getenv("SEMA_ARTIFACT_PREPARATION_ROOT"); root != "" {
		limit, err := strconv.ParseInt(os.Getenv("SEMA_ARTIFACT_PREPARATION_MAX_BYTES"), 10, 64)
		if err == nil {
			err = server.EnableArtifactPreparations(root, limit)
		}
		if err != nil {
			slog.Error("weight preparation disabled: deployed weights wait for an operator", "error", err.Error())
		} else {
			preparationContext, stopPreparation := context.WithCancel(ctx)
			preparationStopped := make(chan struct{})
			go func() { defer close(preparationStopped); server.RunArtifactPreparations(preparationContext) }()
			defer func() { stopPreparation(); <-preparationStopped }()
		}
	}
	// Storage retention is independent of whether public imports are enabled.
	if os.Getenv("SEMA_ARTIFACT_S3_BUCKET") != "" {
		retentionContext, stopRetention := context.WithCancel(ctx)
		retentionStopped := make(chan struct{})
		go func() { defer close(retentionStopped); server.RunArtifactRetention(retentionContext) }()
		defer func() { stopRetention(); <-retentionStopped }()
	}
	go server.RunSweeper(ctx, 2*time.Second)
	bundle := console.Bundle()
	if bundle == nil {
		slog.Info("web console not built into this binary (build with -tags console)")
	}
	// The web console shares the API's origin: every path outside /v1 (ADR-096).
	handler := webconsole.WithConsole(bundle, server.Handler())
	// A separate public API host (api.semafore.app) beside the console's (SEMA_PUBLIC_ORIGIN):
	// one process serves both, and browser pages and sign-in move to the console host.
	if apiOrigin := os.Getenv("SEMA_API_ORIGIN"); apiOrigin != "" {
		split, err := webconsole.SplitHosts(handler, apiOrigin, os.Getenv("SEMA_PUBLIC_ORIGIN"))
		if err != nil {
			return fmt.Errorf("SEMA_API_ORIGIN must be an exact https origin other than SEMA_PUBLIC_ORIGIN: %w", err)
		}
		handler = split
	}
	handler = newAPIReadiness(ctx, store, apiReadyCache).wrap(handler)
	return serveHTTP(ctx, listen, handler, "deploy api ready")
}

// workerIngressAuthority loads the ingress CA from operator-owned PEM files.
func workerIngressAuthority() (*ingress.Authority, error) {
	certPath, keyPath := os.Getenv("SEMA_WORKER_INGRESS_CA_CERT"), os.Getenv("SEMA_WORKER_INGRESS_CA_KEY")
	if certPath == "" || keyPath == "" {
		return nil, errors.New("worker enrollment requires SEMA_WORKER_INGRESS_CA_CERT and SEMA_WORKER_INGRESS_CA_KEY")
	}
	cert, err := os.ReadFile(certPath)
	if err != nil {
		return nil, err
	}
	key, err := os.ReadFile(keyPath)
	if err != nil {
		return nil, err
	}
	defer clear(key)
	return ingress.NewAuthority(cert, key)
}

// gatewayIngressClient loads the optional gateway client credential for worker ingress.
func gatewayIngressClient() (*ingress.GatewayClient, error) {
	caPath, certPath, keyPath := os.Getenv("SEMA_GATEWAY_INGRESS_CA"), os.Getenv("SEMA_GATEWAY_INGRESS_CERT"), os.Getenv("SEMA_GATEWAY_INGRESS_KEY")
	if caPath == "" && certPath == "" && keyPath == "" {
		return nil, nil
	}
	var files [3][]byte
	for i, path := range []string{caPath, certPath, keyPath} {
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, errors.New("gateway ingress requires SEMA_GATEWAY_INGRESS_CA, _CERT and _KEY files")
		}
		files[i] = data
	}
	defer clear(files[2])
	return ingress.NewGatewayClient(files[0], files[1], files[2])
}

// ec2WorkerProfile is the pinned worker launch profile shared by the identity verifier (API)
// and the launcher (controller), so both enforce the same placement.
func ec2WorkerProfile(region string) ec2prov.Profile {
	return ec2prov.Profile{
		Region: region, Account: os.Getenv("SEMA_WORKER_EC2_ACCOUNT"), Image: os.Getenv("SEMA_WORKER_EC2_AMI"),
		AvailabilityZone: os.Getenv("SEMA_WORKER_EC2_ZONE"),
		InstanceType:     os.Getenv("SEMA_WORKER_EC2_TYPE"), Subnet: os.Getenv("SEMA_WORKER_EC2_SUBNET"),
		VPC: os.Getenv("SEMA_WORKER_EC2_VPC"), InstanceProfile: os.Getenv("SEMA_WORKER_EC2_INSTANCE_PROFILE"),
		SecurityGroup: os.Getenv("SEMA_WORKER_EC2_SECURITY_GROUP"),
	}
}

// ec2Launcher builds the controller's EC2 provider from the shared profile, bootstrap inputs
// and process-only launcher credentials (never the observer's, never from files).
func ec2Launcher() (*ec2prov.Launcher, error) {
	region := os.Getenv("SEMA_WORKER_EC2_REGION")
	appPort, appErr := strconv.Atoi(os.Getenv("SEMA_EC2_APP_PORT"))
	if region == "" || appErr != nil {
		return nil, errors.New("EC2 controller requires SEMA_WORKER_EC2_REGION and SEMA_EC2_APP_PORT")
	}
	ingressPort, icePort, err := ec2WorkerRoutePorts()
	if err != nil {
		return nil, err
	}
	return newEC2Launcher(ec2prov.LaunchProfile{
		Profile: ec2WorkerProfile(region), ControlURL: os.Getenv("SEMA_EC2_CONTROL_URL"),
		AgentPath: os.Getenv("SEMA_EC2_AGENT_PATH"), AgentSHA256: os.Getenv("SEMA_EC2_AGENT_SHA256"),
		AppPort: appPort, IngressPort: ingressPort, ICEUDPPort: icePort,
		DetailedMonitoring: os.Getenv("SEMA_EC2_DETAILED_MONITORING") == "1",
	})
}

func ec2WorkerRoutePorts() (int, int, error) {
	ingressPort, err := strconv.Atoi(os.Getenv("SEMA_EC2_INGRESS_PORT"))
	if err != nil {
		return 0, 0, errors.New("SEMA_EC2_INGRESS_PORT must be a port number")
	}
	icePort := 0
	if raw := os.Getenv("SEMA_EC2_ICE_UDP_PORT"); raw != "" {
		port, err := strconv.Atoi(raw)
		if err != nil {
			return 0, 0, errors.New("SEMA_EC2_ICE_UDP_PORT must be a port number")
		}
		icePort = port
	}
	return ingressPort, icePort, nil
}

func newEC2Launcher(profile ec2prov.LaunchProfile) (*ec2prov.Launcher, error) {
	credentials, explicit, err := awsCredentials("SEMA_EC2_LAUNCHER")
	if err != nil {
		return nil, err
	}
	if explicit && os.Getenv("SEMA_EC2_LAUNCHER_ACCESS_KEY") == os.Getenv("SEMA_WORKER_EC2_ACCESS_KEY") {
		return nil, errors.New("EC2 controller requires launcher keys distinct from the observer's")
	}
	return ec2prov.NewLauncher(profile, credentials)
}

// awsCredentials returns process-only keys from <prefix>_ACCESS_KEY, _SECRET_KEY and
// _SESSION_TOKEN, or the EC2 instance role when <prefix>_CREDENTIALS=instance-role, so a
// control plane on EC2 never needs a key copied to the instance.
// orgSecretKMSSealer is KMS envelope encryption for organization secret versions (CORE-02e)
// when SEMA_APP_ORG_SECRET_KMS_KEY_ARN names a canonical key ARN. Credentials come from
// SEMA_SECRET_KMS_CREDENTIALS (keys or instance-role), as for the platform's other AWS roles.
// The static organization key remains the legacy key that opens versions sealed before KMS.
func orgSecretKMSSealer(legacy []byte) (appsecret.VersionSealer, error) {
	arn := os.Getenv("SEMA_APP_ORG_SECRET_KMS_KEY_ARN")
	if arn == "" {
		return nil, nil
	}
	region, err := appsecret.KeyRegion(arn)
	if err != nil {
		return nil, fmt.Errorf("SEMA_APP_ORG_SECRET_KMS_KEY_ARN: %w", err)
	}
	credentials, _, err := awsCredentials("SEMA_SECRET_KMS")
	if err != nil {
		return nil, err
	}
	client := kms.New(kms.Options{Region: region, Credentials: credentials})
	return appsecret.KMSSealer{Client: client, KeyARN: arn, Legacy: legacy}, nil
}

func awsCredentials(prefix string) (aws.CredentialsProvider, bool, error) {
	switch os.Getenv(prefix + "_CREDENTIALS") {
	case "instance-role":
		return ec2prov.InstanceRoleCredentials(), false, nil
	case "", "keys":
	default:
		return nil, false, fmt.Errorf("%s_CREDENTIALS must be keys or instance-role", prefix)
	}
	credentials := aws.Credentials{
		AccessKeyID: os.Getenv(prefix + "_ACCESS_KEY"), SecretAccessKey: os.Getenv(prefix + "_SECRET_KEY"),
		SessionToken: os.Getenv(prefix + "_SESSION_TOKEN"),
	}
	if credentials.AccessKeyID == "" || credentials.SecretAccessKey == "" {
		return nil, false, fmt.Errorf("%s requires process-only keys or %s_CREDENTIALS=instance-role", prefix, prefix)
	}
	return aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) { return credentials, nil }), true, nil
}

func ec2WorkerVerifier(region string) (*ec2prov.IdentityVerifier, error) {
	ingressPort, icePort, err := ec2WorkerRoutePorts()
	if err != nil {
		return nil, err
	}
	credentials, _, err := awsCredentials("SEMA_WORKER_EC2")
	if err != nil {
		return nil, err
	}
	return ec2prov.NewIdentityVerifier(ec2WorkerProfile(region), credentials, ingressPort, icePort)
}

func hostedArtifactStore(bucket string) (*appartifact.ObjectStore, error) {
	endpoint, region := os.Getenv("SEMA_ARTIFACT_S3_ENDPOINT"), os.Getenv("SEMA_ARTIFACT_S3_REGION")
	if artifactEndpoint(endpoint) != nil || region == "" {
		return nil, errors.New("artifact storage requires SEMA_ARTIFACT_S3_REGION and an HTTPS or numeric loopback SEMA_ARTIFACT_S3_ENDPOINT")
	}
	return s3ArtifactStore(endpoint, region, bucket, platformArtifactPrefix)
}

// platformArtifactStore is the controller's read of the platform store, for placement copies.
func platformArtifactStore() (*appartifact.ObjectStore, error) {
	bucket := os.Getenv("SEMA_ARTIFACT_S3_BUCKET")
	if bucket == "" {
		return nil, errors.New("SEMA_ARTIFACT_S3_BUCKET is required")
	}
	return hostedArtifactStore(bucket)
}

func isLoopbackListen(listen string) bool {
	host, _, err := net.SplitHostPort(listen)
	return err == nil && net.ParseIP(host).IsLoopback()
}

// splitOrigins parses --allowed-origins; the proxy validates each origin's exact form.
func splitOrigins(value string) []string {
	var origins []string
	for _, origin := range strings.Split(value, ",") {
		if origin = strings.TrimSpace(origin); origin != "" {
			origins = append(origins, origin)
		}
	}
	return origins
}

// admissionBounds are the durable gateway's optional admission limits (ADR-090).
type admissionBounds struct {
	capacityWakeups                 bool
	queue, scaleReaction, admission time.Duration
	// concurrency and waiting are the per-gateway admission limit and its queue (plan 25 D3);
	// zero uses the defaults derived from the pool.
	concurrency, waiting int
	// Hardening 2026-12-17, each off by default: refusals as demand, the short wait and the
	// failover ride (appdir.GatewayConfig).
	refusalDemand                            bool
	refusalHalfLife, shortWait, failoverRide time.Duration
}

// drainBounds is the durable gateway's planned stop (ADR-094): readiness fails for
// readinessWait while sessions are still served, then new requests are refused while relayed
// sessions continue for up to drain. Zero values stop at once.
type drainBounds struct{ readinessWait, drain time.Duration }

const maxDrainBound = 5 * time.Minute

func (d drainBounds) validate() error {
	if d.readinessWait < 0 || d.drain < 0 || d.readinessWait > maxDrainBound || d.drain > maxDrainBound {
		return fmt.Errorf("--readiness-wait and --drain-timeout must be between 0 and %s", maxDrainBound)
	}
	return nil
}

func runDurableGateway(ctx context.Context, store *appdir.Store, id, listen string, ttl time.Duration, bounds admissionBounds, drain drainBounds, sessionGrants, serverTiming bool, allowedOrigins []string, relays []appdir.RelayControl, reg prometheus.Registerer, links workerPathConfig, realtimeFront bool) (result error) {
	if err := gateway.ValidateAllowedOrigins(allowedOrigins); err != nil {
		return err
	}
	if realtimeFront && realtimeServices == nil {
		// Refused before the gateway joins the directory.
		return errRealtimeUnavailable
	}
	var appMetrics *gateway.AppMetrics
	if reg != nil {
		var err error
		if appMetrics, err = gateway.NewAppMetrics(reg); err != nil {
			return err
		}
	}
	ingressClient, err := gatewayIngressClient()
	if err != nil {
		return err
	}
	stopLinks, err := startGatewayLinks(ctx, store, ingressClient, links)
	if err != nil {
		return err
	}
	defer stopLinks()
	cfg := appdir.GatewayConfig{Store: store, ID: id, Address: listen, TTL: ttl, QueueTimeout: bounds.queue, ScaleReaction: bounds.scaleReaction, SessionGrants: sessionGrants,
		AdmissionConcurrency: bounds.concurrency, AdmissionQueue: bounds.waiting, CapacityWakeups: bounds.capacityWakeups,
		RefusalDemand: bounds.refusalDemand, RefusalHalfLife: bounds.refusalHalfLife, ShortWait: bounds.shortWait, FailoverRide: bounds.failoverRide}
	if ingressClient != nil {
		// The same credential probes prepared replicas through their ingress and dials them.
		cfg.Ingress = ingressClient
	}
	if len(relays) > 0 {
		cfg.Relays = appdir.TURNRelays{Relays: relays}
	}
	authority, err := appdir.NewGateway(ctx, cfg)
	if err != nil {
		return err
	}
	cleanupTimeout := 30 * time.Second
	// The durable authority moves never-connected sessions and marks unreachable replicas
	// (ADR-093); the proxy finds both by interface.
	var _ gateway.AppRerouteAuthority = authority
	var _ gateway.AppReplicaHealth = authority
	// Streaming requests are metered from their dispatch to the replica (Plan 39 B1).
	var _ gateway.AppDispatchAuthority = authority
	proxyConfig := gateway.AppProxyConfig{
		AdmissionTimeout: bounds.admission,
		Authority:        authority, Authenticator: authority, CleanupTimeout: cleanupTimeout,
		AllowedOrigins: allowedOrigins, Logger: slog.Default(), Metrics: appMetrics,
		ServerTiming: serverTiming,
	}
	if ingressClient != nil {
		proxyConfig.Ingress = ingressClient
	}
	if sessionGrants {
		proxyConfig.GrantAuthority = authority
		// WebRTC admission redeems the same grants. Without --turn-control-url no relay is
		// configured and sessions get no ICE servers (local development only).
		proxyConfig.WebRTC = authority
	}
	proxy, err := gateway.NewAppProxy(proxyConfig)
	if err != nil {
		return err
	}
	var served drainingProxy = proxy
	summary := &admissionSummary{gateway: authority}
	if realtimeFront {
		front, err := newRealtimeFrontDoor(store, proxy)
		if err != nil {
			return err
		}
		summary.accruals = front
		served = realtimeRouter{drainingProxy: proxy, front: front}
	}
	// The directory lease outlives the signal: a draining gateway must keep renewing it, or the
	// directory would sweep the sessions it is still relaying as gateway_lost (ADR-094).
	lifetime, cancel := context.WithCancel(context.WithoutCancel(ctx))
	defer cancel()
	runDone := make(chan error, 1)
	go func() { runDone <- authority.Run(lifetime) }()
	go runAdmissionSummary(lifetime, summary)
	defer func() {
		cleanup, done := context.WithTimeout(context.Background(), cleanupTimeout)
		defer done()
		result = errors.Join(result, proxy.Close(cleanup))
		cancel()
		result = errors.Join(result, <-runDone)
		result = errors.Join(result, authority.Leave(cleanup))
	}()
	readiness := gateway.NewReadiness(authority.Serving)
	return serveDraining(ctx, listen, served, readiness, drain, "durable app gateway ready")
}

// drainingProxy is the part of the proxy a planned stop uses.
type drainingProxy interface {
	http.Handler
	Drain()
	Idle(context.Context) error
}

// serveDraining serves the proxy and its readiness check until ctx ends, then stops in the
// ADR-094 order: fail readiness, keep serving for the readiness wait, refuse new requests
// while relayed sessions continue for up to the drain, then stop the listener. The caller
// closes what is left.
func serveDraining(ctx context.Context, listen string, proxy drainingProxy, readiness *gateway.Readiness, drain drainBounds, ready string) error {
	listener, err := net.Listen("tcp", listen)
	if err != nil {
		return err
	}
	server := &http.Server{Handler: gateway.WithReadiness(readiness, proxy), ReadHeaderTimeout: 5 * time.Second}
	served := make(chan error, 1)
	go func() { served <- server.Serve(listener) }()
	slog.Info("server ready", "role", ready, "listen", listener.Addr().String())
	select {
	case err := <-served:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return fmt.Errorf("server: %w", err)
	case <-ctx.Done():
	}
	readiness.Fail()
	slog.Info("gateway stopping: readiness failed", "readiness_wait", drain.readinessWait, "drain", drain.drain)
	if err := waitOrServed(drain.readinessWait, served); err != nil {
		return err
	}
	proxy.Drain()
	if drain.drain > 0 {
		idle, done := context.WithTimeout(context.Background(), drain.drain)
		err := proxy.Idle(idle)
		done()
		slog.Info("gateway drained", "complete", err == nil)
	}
	shutdown, done := context.WithTimeout(context.Background(), 10*time.Second)
	defer done()
	return server.Shutdown(shutdown)
}

// waitOrServed waits d, returning early with an error only if the server stopped by itself.
func waitOrServed(d time.Duration, served <-chan error) error {
	if d <= 0 {
		return nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case err := <-served:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return fmt.Errorf("server: %w", err)
	}
}

// serveHTTP serves until ctx ends. TLS terminates in front of these processes.
func serveHTTP(ctx context.Context, listen string, handler http.Handler, ready string) error {
	listener, err := net.Listen("tcp", listen)
	if err != nil {
		return err
	}
	server := &http.Server{Handler: handler, ReadHeaderTimeout: 5 * time.Second}
	served := make(chan error, 1)
	go func() { served <- server.Serve(listener) }()
	slog.Info("server ready", "role", ready, "listen", listener.Addr().String())
	select {
	case <-ctx.Done():
		shutdown, done := context.WithTimeout(context.Background(), 10*time.Second)
		defer done()
		return server.Shutdown(shutdown)
	case err := <-served:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return fmt.Errorf("server: %w", err)
	}
}

// workerProvisionGrace is the boot-and-enrollment time a worker gets before the app's startup
// timeout begins. A negative flag selects the provider default: none for local containers,
// ten minutes for a remote VM (EC2 or an exec-provider cloud), which must boot and enroll.
func workerProvisionGrace(provider any, flag time.Duration) time.Duration {
	if flag >= 0 {
		return flag
	}
	switch provider.(type) {
	case *dockerprov.Provider:
		return 0
	case *localWorkerProvider:
		// A local prepared worker still enrolls and pulls the app image before it starts.
		return localWorkerProvisionGrace
	}
	return defaultWorkerProvisionGrace
}

const (
	defaultWorkerProvisionGrace = 10 * time.Minute
	localWorkerProvisionGrace   = 2 * time.Minute
)

// workerVerifiers selects the worker identity verifier. EC2 workers prove their signed instance
// identity, keyed by launch profile. The local stack's workers (Plan 20) are unprofiled and
// prove only their provider reference, so that verifier needs a loopback API and loopback
// object storage, and is never combined with EC2. Nil means worker enrollment is off.
func workerVerifiers(listen string, getenv func(string) string) (appapi.WorkerIdentityVerifier, error) {
	local := getenv("SEMA_WORKER_LOCAL_IDENTITY")
	if local != "" && local != "1" {
		return nil, errors.New("SEMA_WORKER_LOCAL_IDENTITY must be 1 or unset")
	}
	adapters := controllerProviderAdapters(dockerprov.Config{}, nil)
	if catalog := getenv("SEMA_WORKER_PROVIDER_CATALOG"); catalog != "" {
		if local != "" {
			return nil, errors.New("local identity cannot be combined with hosted catalog")
		}
		for _, a := range adapters {
			if a.Verifier != nil && getenv(a.IdentityEnvironment) != "" {
				return nil, errors.New("select the worker catalog or legacy identity settings, not both")
			}
		}
		return workerProfileCatalog(catalog, getenv, adapters)
	}
	names := make([]string, 0, len(adapters))
	for name := range adapters {
		names = append(names, name)
	}
	sort.Strings(names)
	if local == "1" {
		for _, name := range names {
			a := adapters[name]
			if a.Verifier != nil && getenv(a.IdentityEnvironment) != "" {
				return nil, errors.New("SEMA_WORKER_LOCAL_IDENTITY cannot be combined with hosted workers")
			}
		}
		endpoint, err := url.Parse(getenv("SEMA_ARTIFACT_S3_ENDPOINT"))
		if !isLoopbackListen(listen) || err != nil || endpoint.Scheme != "http" || !net.ParseIP(endpoint.Hostname()).IsLoopback() {
			return nil, errors.New("SEMA_WORKER_LOCAL_IDENTITY requires a numeric loopback API listen address and object storage")
		}
		return appapi.LocalWorkerIdentity{}, nil
	}
	byProvider := map[string]appapi.WorkerIdentityVerifier{}
	for _, name := range names {
		a := adapters[name]
		if a.Verifier == nil || getenv(a.IdentityEnvironment) == "" {
			continue
		}
		verifier, err := a.Verifier(getenv)
		if err != nil {
			return nil, err
		}
		byProvider[a.IdentityPrefix] = verifier
	}
	if len(byProvider) > 0 {
		return appapi.NewWorkerIdentityRegistry(byProvider)
	}
	return nil, nil
}

// agentPull returns the agent's pull step. A placement mirror is pulled with the placement's own
// credential (ADR-112); an app with operator-stored registry credentials uses those; anything
// else is left to the runtime's pull on create.
func agentPull(secret []byte, placementAuth agent.PlacementRegistryAuth,
	pull func(context.Context, string, string, appsecret.RegistryAuth) error,
) func(context.Context, appdir.AppRecord, appspec.Spec) error {
	return agentPullWith(secret, placementAuth, nil, pull)
}

// agentPullWith is agentPull that first joins the worker's image prefetch (ADR-150): when the
// verified mirror reference was already pulled beside the weight download, it is not pulled
// again. A failed or missing prefetch falls through to the ordinary pull.
func agentPullWith(secret []byte, placementAuth agent.PlacementRegistryAuth, prefetch *agent.ImagePrefetch,
	pull func(context.Context, string, string, appsecret.RegistryAuth) error,
) func(context.Context, appdir.AppRecord, appspec.Spec) error {
	return func(ctx context.Context, rec appdir.AppRecord, spec appspec.Spec) error {
		if rec.ResolvedImage != nil && rec.ResolvedImage.PullReference != "" && placementAuth != nil {
			if err := rec.ResolvedImage.ValidateFor(spec.Image); err != nil {
				return err
			}
			if prefetch.Ready(ctx, rec.ResolvedImage.Pull()) {
				return nil
			}
			auth, ok, err := placementAuth(rec.ResolvedImage.Pull())
			if err != nil {
				return err
			}
			if ok {
				return pull(ctx, "docker", rec.ResolvedImage.Pull(), auth)
			}
		}
		if len(rec.RegistryAuth) == 0 {
			return nil
		}
		if secret == nil {
			return errors.New("app needs private registry credentials but this agent has no operator key")
		}
		auth, err := appsecret.Open(secret, rec.RegistryAuth)
		if err != nil {
			return err
		}
		image := spec.Image
		if rec.ResolvedImage != nil {
			image = rec.ResolvedImage.Pull()
		}
		return pull(ctx, "docker", image, auth)
	}
}

// validateDemandPolicy refuses hardening settings outside their ranges before anything starts.
func validateDemandPolicy(p appdir.DemandPolicy, shortWait, failoverRide time.Duration) error {
	if p.RefusalHalfLife < 0 || p.RefusalMaxStep < 0 || p.CatalogMinWarm < 0 || p.CatalogMinWarm > 64 ||
		p.CatalogHeadroomPercent < 0 || p.CatalogHeadroomPercent > 100 || shortWait < 0 || shortWait > time.Minute ||
		failoverRide < 0 || failoverRide > 5*time.Minute {
		return errors.New("--refusal-*, --catalog-*, --short-wait (at most 1m) and --failover-ride (at most 5m) must be in range")
	}
	for _, tier := range p.CatalogTiers {
		if tier != "preview" && tier != "tuned" {
			return fmt.Errorf("--catalog-warm-tiers: unknown serving tier %q (preview or tuned)", tier)
		}
	}
	return nil
}
