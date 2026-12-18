import { useEffect } from "react";
import { Navigate, Route, Routes, useLocation, useParams } from "react-router";
import { ApiError } from "./api/client";
import { useIdentity, useOrgs } from "./api/hooks";
import { Shell } from "./components/Shell";
import { Skeleton } from "./components/ui";
import { ModelFeatureGate } from "./components/ModelFeatureGate";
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
import { Apps } from "./pages/Apps";
import { Audit } from "./pages/Audit";
import { CliAuthorize } from "./pages/CliAuthorize";
import { CreateOrg } from "./pages/auth/CreateOrg";
import { Login, RequireSignIn, Signup } from "./pages/auth/Login";
import { Blocked } from "./pages/Gate";
import { Landing } from "./pages/marketing/Landing";
import { Billing } from "./pages/Billing";
import { Keys } from "./pages/Keys";
import { ModelDetail } from "./pages/ModelDetail";
import { Models } from "./pages/Models";
import { Overview } from "./pages/Overview";
import { Settings } from "./pages/Settings";
import { Team } from "./pages/Team";
import { Usage } from "./pages/Usage";
import { DeployDedicated } from "./pages/realtime/DeployDedicated";
import { Explore, ExploreModel, GoModel, OrgCatalog, OrgModelPage } from "./pages/realtime/RealtimeRoutes";
import { TestMode } from "./pages/realtime/TestMode";
import { REALTIME_CONSOLE } from "./lib/realtime/flags";
import { CONSOLE_ORIGIN, isLocalHost, isMarketingHost, landingHref } from "./lib/hosts";

function OrgRoutes() {
  const { org: orgId } = useParams();
  const orgs = useOrgs();
  const identity = useIdentity();
  if (orgs.isPending) {
    return (
      <div className="gate" aria-busy="true">
        <Skeleton width={180} height={18} />
      </div>
    );
  }
  if (orgs.isError) {
    // Signed out: every console address, the bare one included, asks to sign in.
    if (orgs.error instanceof ApiError && orgs.error.kind === "unauthorized") return <RequireSignIn />;
    return <Blocked title="The console could not start" error={orgs.error} retry={() => void orgs.refetch()} />;
  }
  const first = orgs.data[0];
  if (first === undefined) {
    return <CreateOrg email={identity.data?.email} />;
  }
  const org = orgs.data.find((o) => o.id === orgId);
  if (org === undefined) return <Navigate to={`/${first.id}`} replace />;
  return <Shell org={org} orgs={orgs.data} />;
}

/** On semafore.app, any console address continues on the console host. */
function ToConsole() {
  const { pathname, search } = useLocation();
  useEffect(() => {
    window.location.replace(CONSOLE_ORIGIN + pathname + search);
  }, [pathname, search]);
  return null;
}

/** The landing page lives on semafore.app; a hosted console sends /welcome there. */
function ToLanding() {
  useEffect(() => {
    window.location.replace(landingHref(window.location.hostname));
  }, []);
  return null;
}

/** semafore.app shows only the landing page; it never calls the API or holds a session. */
function MarketingSite() {
  return (
    <Routes>
      <Route path="/" element={<Landing />} />
      <Route path="*" element={<ToConsole />} />
    </Routes>
  );
}

export function App() {
  if (isMarketingHost(window.location.hostname)) return <MarketingSite />;
  return (
    <Routes>
      {/* Account-level: approving a CLI sign-in needs no organization (ADR-098). */}
      <Route path="/cli/authorize" element={<CliAuthorize />} />
      {/* Public pages. Static paths outrank /:org, so these names are never read as organization IDs. */}
      <Route path="/welcome" element={isLocalHost(window.location.hostname) ? <Landing /> : <ToLanding />} />
      <Route path="/login" element={<Login />} />
      <Route path="/signup" element={<Signup />} />
      {REALTIME_CONSOLE && (
        <>
          <Route path="/explore" element={<Explore />} />
          <Route path="/explore/:owner/:name/:tab?" element={<ExploreModel />} />
          <Route path="/go/models/:owner/:name" element={<GoModel />} />
        </>
      )}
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
          <Route path="settings" element={<Navigate to="../logs" replace />} />
        </Route>
        <Route element={<ModelFeatureGate />}>
          <Route path="models" element={<Models />} />
          <Route path="models/:model" element={<ModelDetail />} />
          <Route path="billing" element={<Billing />} />
        </Route>
        {REALTIME_CONSOLE && (
          <>
            <Route path="catalog" element={<OrgCatalog />} />
            <Route path="catalog/:owner/:name/deploy" element={<DeployDedicated />} />
            <Route path="catalog/:owner/:name/:tab?" element={<OrgModelPage />} />
            <Route path="test-mode" element={<TestMode />} />
          </>
        )}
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
