// Route bodies for the realtime console (Plan 39 R5), all behind VITE_SEMA_REALTIME_CONSOLE.
// Signed in: /:org/catalog, /:org/catalog/:owner/:name/:tab?, …/deploy and /:org/test-mode.
// Public: /explore and /explore/:owner/:name (samples, benchmarks, price, licence; no talking),
// and /go/models/:owner/:name, where sign-up returns to land in the playground.
// Realtime styles load with the realtime pages only (they are lazy chunks).
import "../../styles/playground.css";
import type { ReactNode } from "react";
import { Link, Navigate, useParams } from "react-router";
import { ApiError } from "../../api/client";
import { useOrgs } from "../../api/hooks";
import { useOrg } from "../../components/Shell";
import { Skeleton } from "../../components/ui";
import { Blocked } from "../Gate";
import { RequireSignIn } from "../auth/Login";
import { CatalogView } from "./Catalog";
import { ModelPage } from "./ModelPage";

function PublicLayout({ children }: { children: ReactNode }) {
  return (
    <div className="pg-public">
      <header className="pg-public-top">
        <Link className="brand" to="/explore">
          <span className="brand-name">Semafore</span>
          <span className="brand-tag">Models</span>
        </Link>
        <nav className="pg-row">
          <Link className="btn btn-sm" to="/login">
            Sign in
          </Link>
          <Link className="btn btn-sm btn-primary" to="/signup">
            Sign up · $5 free
          </Link>
        </nav>
      </header>
      <main className="content">{children}</main>
    </div>
  );
}

export function Explore() {
  return (
    <PublicLayout>
      <CatalogView base="/explore" orgId={null} />
    </PublicLayout>
  );
}

export function ExploreModel() {
  return (
    <PublicLayout>
      <ModelPage orgId={null} catalogBase="/explore" />
    </PublicLayout>
  );
}

/** Where sign-up from a model page returns: the first organization's playground for that model. */
export function GoModel() {
  const { owner = "", name = "" } = useParams();
  const orgs = useOrgs();
  if (orgs.isPending) return <Skeleton width={180} height={18} />;
  if (orgs.isError) {
    if (orgs.error instanceof ApiError && orgs.error.kind === "unauthorized") return <RequireSignIn />;
    return <Blocked title="The console could not start" error={orgs.error} retry={() => void orgs.refetch()} />;
  }
  const first = orgs.data[0];
  // No organization yet: the console root asks for one first.
  if (first === undefined) return <Navigate to="/" replace />;
  return <Navigate to={`/${encodeURIComponent(first.id)}/catalog/${encodeURIComponent(owner)}/${encodeURIComponent(name)}/playground?welcome=1`} replace />;
}

export function OrgCatalog() {
  const { org } = useOrg();
  return <CatalogView base={`/${org.id}/catalog`} orgId={org.id} />;
}

export function OrgModelPage() {
  const { org } = useOrg();
  return <ModelPage orgId={org.id} catalogBase={`/${org.id}/catalog`} />;
}
