import type { ReactNode } from "react";
import type { ConsoleColdStart } from "../api/schemas";
import { Card, Empty } from "./ui";
import { formatCount, formatLatency, formatMinutes } from "../lib/format";

/** Launch milestone codes are fixed platform words; give the console readable labels. */
const STEP_LABELS: Readonly<Record<string, string>> = {
  running: "Provider running",
  challenge_issued: "Challenge issued",
  credential_redeemed: "Credential redeemed",
  agent_joined: "Agent joined",
  artifact_grants_issued: "Artifact grants",
  artifact_verified: "Artifact verified",
  replica_claimed: "Replica claimed",
  admittable: "Gateway path healthy",
};

const label = (name: string): string => STEP_LABELS[name] ?? name.replaceAll("_", " ");

/** The console's label for one recorded launch step. */
export const startStepLabel = label;

const seconds = (value: number | undefined): string => formatLatency(value === undefined ? undefined : value * 1000);

/** Cold start by step: medians over completed launches in the window (P22-A2/A4). */
export function ColdStartCard({ start, action }: { start: ConsoleColdStart; action?: ReactNode }) {
  const total = start.admittable_p50_seconds;
  return (
    <Card
      title="Cold start"
      note={`${formatCount(start.launches)} launches · ${start.window} · p50 ${total === undefined ? "—" : formatMinutes(total / 60)} to admittable`}
      action={action}
      flush
    >
      {start.steps.length === 0 ? (
        <Empty title="No launches in this window">Launch steps appear once a worker starts from a recorded intent.</Empty>
      ) : (
        <div className="table-wrap">
          <table className="data">
            <thead>
              <tr>
                <th>Step</th>
                <th className="right">Workers</th>
                <th className="right">Median</th>
                <th className="right">p95</th>
              </tr>
            </thead>
            <tbody>
              {start.steps.map((step) => (
                <tr key={step.name}>
                  <td>{label(step.name)}</td>
                  <td className="right num">{formatCount(step.count)}</td>
                  <td className="right num">{seconds(step.p50_seconds)}</td>
                  <td className="right num">{seconds(step.p95_seconds)}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </Card>
  );
}
