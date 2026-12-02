import { Link } from "react-router";
import { firstRunSteps, recalledStarter } from "../lib/onboarding";
import { Card, Copy } from "./ui";

/** The way from a new organization to its first live session. Shown until an app exists. */
export function FirstRun({ orgId }: { orgId: string }) {
  const starter = recalledStarter(orgId);
  const steps = firstRunSteps(starter);
  return (
    <Card
      title="Get your first app live"
      note={`About ten minutes · ${starter.title} starter`}
      action={
        <Link className="btn btn-sm" to="apps">
          Apps
        </Link>
      }
    >
      <ol className="first-run">
        {steps.map((step, i) => (
          <li key={step.title}>
            <span className="first-run-n" aria-hidden="true">
              {i + 1}
            </span>
            <div className="first-run-body">
              <strong>{step.title}</strong>
              <span className="faint">{step.detail}</span>
              {step.command && <Copy value={step.command} />}
            </div>
          </li>
        ))}
      </ol>
    </Card>
  );
}
