"""Observation of the local stack: process, container and database samples (Plan 20).

The staging target has its own sampler with the same interface (start, then stop to collect).
"""

import json
import subprocess
import threading
import time


class ProcessSampler(threading.Thread):
    """Samples platform processes, Docker containers and PostgreSQL every two seconds.

    Containers are sampled with docker stats: cAdvisor under Docker Desktop reports no
    container names. Worker app containers carry the semaphore.agent label.
    """

    def __init__(self, stack):
        """Prepare to sample the stack's processes, containers and database."""
        super().__init__(daemon=True)
        self.stack, self.samples, self.containers, self.postgres = stack, [], [], []
        self.stopped = threading.Event()

    def stop(self):
        """Stop sampling and return the samples, keyed as the run report reads them."""
        self.stopped.set()
        self.join()
        return {
            "process_samples": self.samples,
            "container_samples": self.containers,
            "postgres_samples": self.postgres,
        }

    def run(self):
        """Sample until stopped."""
        while not self.stopped.wait(2):
            self.sample_processes()
            self.sample_containers()
            self.sample_postgres()

    def sample_processes(self):
        """Record CPU and resident memory of each running platform process."""
        pids = {str(p.pid): n for n, p in self.stack.processes.items() if p.poll() is None}
        if not pids:
            return
        out = subprocess.run(
            ["ps", "-o", "pid=,rss=,%cpu=", "-p", ",".join(pids)],
            capture_output=True,
            text=True,
            check=False,
        ).stdout
        at = time.time()
        for line in out.splitlines():
            pid, rss, cpu = line.split()
            self.samples.append(
                {"at": at, "process": pids[pid], "rss_kib": int(rss), "cpu_percent": float(cpu)}
            )

    def sample_containers(self):
        """Record CPU and memory of this run's containers and every worker app container."""
        ids = set()
        for label in (f"com.docker.compose.project={self.stack.project}", "semaphore.agent"):
            listed = subprocess.run(
                ["docker", "ps", "-q", "--filter", f"label={label}"],
                capture_output=True,
                text=True,
                check=False,
            ).stdout
            ids.update(listed.split())
        if not ids:
            return
        out = subprocess.run(
            ["docker", "stats", "--no-stream", "--format", "{{json .}}", *sorted(ids)],
            capture_output=True,
            text=True,
            check=False,
        ).stdout
        at = time.time()
        for line in out.splitlines():
            row = json.loads(line)
            used = row.get("MemUsage", "0B / 0B").split("/")[0].strip()
            self.containers.append(
                {
                    "at": at,
                    "name": row.get("Name", "?"),
                    "cpu_percent": float(row.get("CPUPerc", "0%").rstrip("%") or 0),
                    "mem_mib": mebibytes(used),
                }
            )

    def sample_postgres(self):
        """Record the platform's database connections, active queries and lock waits."""
        query = (
            "SELECT count(*), count(*) FILTER (WHERE state='active'), "
            "count(*) FILTER (WHERE wait_event_type='Lock') "
            "FROM pg_stat_activity WHERE datname='sema'"
        )
        result = subprocess.run(
            [
                "docker",
                "exec",
                f"{self.stack.project}-postgres-1",
                "psql",
                "-U",
                "sema",
                "-d",
                "sema",
                "-At",
                "-F",
                ",",
                "-c",
                query,
            ],
            capture_output=True,
            text=True,
            check=False,
        )
        parts = result.stdout.strip().split(",")
        if result.returncode == 0 and len(parts) == 3:
            total, active, waiting = (int(p) for p in parts)
            self.postgres.append(
                {"at": time.time(), "connections": total, "active": active, "lock_waits": waiting}
            )


def mebibytes(text):
    """Convert a docker stats size such as 12.5MiB or 1.2GiB to MiB."""
    units = {
        "B": 1 / 2**20,
        "KiB": 1 / 1024,
        "kB": 1 / 1024,
        "MiB": 1,
        "MB": 1,
        "GiB": 1024,
        "GB": 1024,
    }
    for unit in sorted(units, key=len, reverse=True):
        if text.endswith(unit):
            return round(float(text[: -len(unit)]) * units[unit], 2)
    return 0.0
