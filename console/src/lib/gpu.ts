import type { WorkerGPU } from "../api/schemas";

/** A reading older than this is shown as stale: the agent reports every ten seconds (ADR-107). */
const STALE_MS = 60_000;

export interface GpuSummary {
  /** Mean use across devices, 0..1. */
  readonly util: number;
  readonly memUsed: number;
  readonly memTotal: number;
  readonly devices: string;
  readonly stale: boolean;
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
  };
}

export function formatMiB(mib: number): string {
  if (mib < 1024) return `${Math.round(mib)} MiB`;
  const gib = mib / 1024;
  if (gib >= 100) return `${Math.round(gib)} GiB`;
  return `${gib.toFixed(1).replace(/\.0$/, "")} GiB`;
}
