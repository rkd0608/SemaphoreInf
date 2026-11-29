import { Link, NavLink, Outlet, useOutletContext, useParams } from "react-router";
import { ApiError } from "../../api/client";
import { useApp } from "../../api/hooks";
import type { AppDetail, Organization } from "../../api/schemas";
import { useOrg } from "../../components/Shell";
import { Badge, Empty, Freshness, LoadError, PageHead, Skeleton } from "../../components/ui";

export interface AppContext {
  readonly org: Organization;
  readonly app: AppDetail;
}
export const useAppContext = (): AppContext => useOutletContext<AppContext>();

const TABS = [
  { to: "", label: "Overview", end: true },
  { to: "sessions", label: "Sessions" },
  { to: "workers", label: "Workers" },
  { to: "deployments", label: "Deployments" },
  { to: "logs", label: "Logs" },
  { to: "diagnostics", label: "Diagnostics" },
  { to: "test", label: "Test" },
  { to: "settings", label: "Settings" },
] as const;

export function AppLayout() {
  const { org } = useOrg();
  const { app: name = "" } = useParams();
  const app = useApp(org.id, name);
  const crumb = (
    <>
      <Link to={`/${org.id}/apps`}>Apps</Link>
      <span aria-hidden="true">/</span>
      <span>{name}</span>
    </>
  );

  if (app.isPending) {
    return (
      <>
        <PageHead eyebrow={crumb} title={name} />
        <Skeleton width="60%" height={18} />
      </>
    );
  }
  if (app.data === undefined) {
    const missing = app.error instanceof ApiError && app.error.kind === "not_found";
    return (
      <>
        <PageHead eyebrow={crumb} title={name} />
        {missing ? (
          <Empty title="App not found" action={<Link className="btn" to={`/${org.id}/apps`}>Back to apps</Link>}>
            There is no app with this name in {org.name}, or your role cannot see it.
          </Empty>
        ) : (
          <LoadError error={app.error} retry={() => void app.refetch()} />
        )}
      </>
    );
  }
  return (
    <>
      <PageHead
        eyebrow={crumb}
        title={
          <span style={{ display: "inline-flex", alignItems: "center", gap: 14, flexWrap: "wrap" }}>
            {app.data.app}
            <Badge state={app.data.traffic_phase} />
          </span>
        }
        actions={<Freshness updatedAt={app.dataUpdatedAt} failing={app.isError} />}
      />
      <nav className="tabs" aria-label="App sections">
        {TABS.map((t) => (
          <NavLink key={t.to} to={t.to} end={"end" in t} className={({ isActive }) => `tab${isActive ? " active" : ""}`}>
            {t.label}
          </NavLink>
        ))}
      </nav>
      <Outlet context={{ org, app: app.data } satisfies AppContext} />
    </>
  );
}
