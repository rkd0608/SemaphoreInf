// The app Test tab's realtime playground (mockup 07h): the shared playground on model=<app-name>,
// for apps that declare session.realtime_adapter. Sessions on a dedicated app are not charged per
// minute; the replicas are billed per second, so the meter shows time, not cost.
// Realtime styles load with the realtime pages only (they are lazy chunks).
import "../../styles/playground.css";
import { useMemo } from "react";
import { Link } from "react-router";
import { mintPlaygroundSecret, useRealtimeBilling } from "../../api/realtimeHooks";
import { PlaygroundSession } from "../../components/realtime/PlaygroundSession";
import type { PlaygroundTarget } from "../../components/realtime/usePlayground";
import { Notice } from "../../components/ui";
import { can } from "../../lib/permissions";
import { useAppContext } from "../app/AppLayout";

export function AppPlayground() {
  const { org, app } = useAppContext();
  const billing = useRealtimeBilling(org.id);
  const name = app.app;
  const target = useMemo<PlaygroundTarget>(
    () => ({
      model: name,
      mint: async (preset, signal) => {
        const s = await mintPlaygroundSecret(org.id, { type: "realtime", model: name, ...preset }, signal);
        return { secret: s.value, resolvedModel: s.x_semafore.resolved_model, maxSessionSeconds: s.x_semafore.max_session_seconds, idleTimeoutSeconds: s.x_semafore.idle_timeout_seconds };
      },
    }),
    [org.id, name],
  );
  if (!can(org.role, "deploy")) {
    return <Notice tone="warn">Testing an app needs the deploy role in this organization.</Notice>;
  }
  return (
    <>
      {app.ready_replicas === 0 && (
        <Notice tone="info" icon="clock">
          {name} has no ready replica yet. You can start a session now; it waits for one, and waiting is free. <Link className="pg-link" to={`/${org.id}/apps/${name}`}>App overview</Link>
        </Notice>
      )}
      <PlaygroundSession
        host="app"
        who={name}
        target={target}
        controlSchema={null}
        perMinuteMicros={null}
        billing={billing.data}
        topUpHref={`/${org.id}/billing`}
        replica={{ label: app.spec_summary?.gpu?.type ? `${app.spec_summary.gpu.count || 1}× ${app.spec_summary.gpu.type}` : "your replicas", microsPerHour: null }}
        appLimits={{ maxSessionSeconds: null, idleTimeoutSeconds: null }}
      />
    </>
  );
}
