import { Navigate, Route, Routes, useParams } from "react-router";
import { ApiError } from "./api/client";
import { useOrgs } from "./api/hooks";
import { Shell } from "./components/Shell";
import { Skeleton } from "./components/ui";
import { AppDeployments } from "./pages/app/AppDeployments";
import { AppSessions } from "./pages/app/AppSessions";
import { AppWorkers } from "./pages/app/AppWorkers";
import { SessionDetail } from "./pages/app/SessionDetail";
import { WorkerDetail } from "./pages/app/WorkerDetail";
import { AppDiagnostics } from "./pages/app/AppDiagnostics";
import { AppTest } from "./pages/app/AppTest";
import { AppLayout } from "./pages/app/AppLayout";
import { AppLogs } from "./pages/app/AppLogs";
import { AppOverview } from "./pages/app/AppOverview";
import { AppSettings } from "./pages/app/AppSettings";
import { Apps } from "./pages/Apps";
import { Audit } from "./pages/Audit";
import { CliAuthorize } from "./pages/CliAuthorize";
import { Blocked, SignIn } from "./pages/Gate";
import { Keys } from "./pages/Keys";
import { Overview } from "./pages/Overview";
import { Settings } from "./pages/Settings";
import { Team } from "./pages/Team";
import { Usage } from "./pages/Usage";

function OrgRoutes() {
  const { org: orgId } = useParams();
  const orgs = useOrgs();
  if (orgs.isPending) {
    return (
      <div className="gate" aria-busy="true">
        <Skeleton width={180} height={18} />
      </div>
    );
  }
  if (orgs.isError) {
    if (orgs.error instanceof ApiError && orgs.error.kind === "unauthorized") return <SignIn />;
    return <Blocked title="The console could not start" error={orgs.error} retry={() => void orgs.refetch()} />;
  }
  const first = orgs.data[0];
  if (first === undefined) {
    return <Blocked title="No organization yet">Your account is not a member of an organization. Ask an owner for an invitation, or create one with the CLI.</Blocked>;
  }
  const org = orgs.data.find((o) => o.id === orgId);
  if (org === undefined) return <Navigate to={`/${first.id}`} replace />;
  return <Shell org={org} orgs={orgs.data} />;
}

export function App() {
  return (
    <Routes>
      {/* Account-level: approving a CLI sign-in needs no organization (ADR-098). */}
      <Route path="/cli/authorize" element={<CliAuthorize />} />
      <Route path="/:org?" element={<OrgRoutes />}>
        <Route index element={<Overview />} />
        <Route path="apps" element={<Apps />} />
        <Route path="apps/:app" element={<AppLayout />}>
          <Route index element={<AppOverview />} />
          <Route path="sessions" element={<AppSessions />} />
          <Route path="sessions/:session" element={<SessionDetail />} />
          <Route path="workers" element={<AppWorkers />} />
          <Route path="workers/:worker" element={<WorkerDetail />} />
          <Route path="deployments" element={<AppDeployments />} />
          <Route path="logs" element={<AppLogs />} />
          <Route path="diagnostics" element={<AppDiagnostics />} />
          <Route path="test" element={<AppTest />} />
          <Route path="settings" element={<AppSettings />} />
        </Route>
        <Route path="usage" element={<Usage />} />
        <Route path="team" element={<Team />} />
        <Route path="keys" element={<Keys />} />
        <Route path="audit" element={<Audit />} />
        <Route path="settings" element={<Settings />} />
        <Route path="*" element={<Blocked title="Page not found">That address does not match a page in this console.</Blocked>} />
      </Route>
    </Routes>
  );
}
