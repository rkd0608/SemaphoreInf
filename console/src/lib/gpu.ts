import type { WorkerDevice, WorkerGPU } from "../api/schemas";

/** A reading older than this is shown as stale: the agent reports every ten seconds (ADR-107). */
const STALE_MS = 60_000;

export interface GpuSummary {
  /** Mean use across devices, 0..1. */
  readonly util: number;
  readonly memUsed: number;
  readonly memTotal: number;
  readonly devices: string;
  readonly stale: boolean;
  /** The newest CUDA version the host driver supports, when the agent reports it. */
  readonly cuda?: string;
  /** The host's NVIDIA driver version, when the agent reports it. */
  readonly driver?: string;
}

export function gpuSummary(gpu: WorkerGPU | undefined, now: number): GpuSummary | null {
  if (gpu === undefined || gpu.gpus.length === 0) return null;
  const n = gpu.gpus.length;
  const names = new Set(gpu.gpus.map((g) => g.name));
  const name = gpu.gpus[0]?.name ?? "GPU";
  return {
    util: gpu.gpus.reduce((sum, g) => sum + g.util_pct, 0) / n / 100,
    memUsed: gpu.gpus.reduce((sum, g) => sum + g.mem_used_mib, 0),
    memTotal: gpu.gpus.reduce((sum, g) => sum + g.mem_total_mib, 0),
    devices: names.size > 1 ? `${n} GPUs` : n === 1 ? name : `${n} × ${name}`,
    stale: now - Date.parse(gpu.sampled_at) > STALE_MS,
    cuda: gpu.gpus.find((g) => g.cuda_version)?.cuda_version,
    driver: gpu.gpus.find((g) => g.driver_version)?.driver_version,
  };
}

export function formatMiB(mib: number): string {
  if (mib < 1024) return `${Math.round(mib)} MiB`;
  const gib = mib / 1024;
  if (gib >= 100) return `${Math.round(gib)} GiB`;
  return `${gib.toFixed(1).replace(/\.0$/, "")} GiB`;
}

type Reading = WorkerGPU["gpus"][number];

/** "unknown" when the worker reports no device list (an older API or a dedicated host). */
export type GpuHealth = "healthy" | "out_of_service" | "unknown";

export interface GpuSetRow {
  readonly uuid: string;
  readonly health: GpuHealth;
  /** Why the GPU was taken out of service, in words; empty when healthy. */
  readonly fault: string;
  readonly changedAt?: string;
  readonly reading?: Reading;
}

const FAULTS: Record<string, string> = {
  lost: "GPU lost from the host",
  ecc_uncorrected: "Uncorrected memory error",
  row_remap_failure: "Memory row remap failed",
  row_remap_pending: "Memory row remap pending",
  retired_pages_pending: "Retired memory pages pending",
  nvlink_down: "NVLink down",
};

/** A host fault reason in words (Plan 38 M4 reasons). */
export function faultLabel(reason: string): string {
  const xid = /^xid_(\d+)$/.exec(reason);
  if (xid) return `Fatal GPU error (Xid ${xid[1]})`;
  return FAULTS[reason] ?? reason.replace(/_/g, " ");
}

/**
 * The worker's GPU set, each GPU with its health and latest reading. A shared-host worker lists
 * the set it holds, joined to readings by UUID, so a lost GPU with no reading still shows.
 * A worker with no listed set shows its readings with health unknown, never as healthy.
 * Rows run in device-index order; a GPU with no reading comes last.
 */
export function gpuSetRows(gpu: WorkerGPU | undefined, devices: readonly WorkerDevice[] | undefined): GpuSetRow[] {
  const readings = gpu?.gpus ?? [];
  if (devices === undefined || devices.length === 0) {
    return byIndex(readings.map((r) => ({ uuid: r.uuid ?? String(r.index), health: "unknown", fault: "", reading: r })));
  }
  const byUUID = new Map(readings.filter((r) => r.uuid !== undefined).map((r) => [r.uuid, r]));
  return byIndex(
    devices.map((d): GpuSetRow => {
      const healthy = d.health === "healthy";
      return {
        uuid: d.uuid,
        health: healthy ? "healthy" : "out_of_service",
        fault: healthy ? "" : d.health === "clearing" ? `${faultLabel(d.reason ?? "")} · being returned to service` : faultLabel(d.reason ?? ""),
        changedAt: d.changed_at,
        reading: byUUID.get(d.uuid),
      };
    }),
  );
}

function byIndex(rows: readonly GpuSetRow[]): GpuSetRow[] {
  const at = (r: GpuSetRow): number => r.reading?.index ?? Number.MAX_SAFE_INTEGER;
  return [...rows].sort((x, y) => at(x) - at(y) || x.uuid.localeCompare(y.uuid));
}

export function faultedGPUs(devices: readonly WorkerDevice[] | undefined): number {
  return (devices ?? []).filter((d) => d.health !== "healthy").length;
}

/** The per-replica GPU set an app declares, e.g. "4 × H100"; null without a declared count. */
export function gpuSetLabel(gpu: { type?: string; count?: number } | undefined): string | null {
  if (gpu === undefined) return null;
  const count = gpu.count ?? 0;
  return count === 0 ? "CPU only" : `${count} × ${gpu.type ?? "GPU"}`;
}
