// The realtime console's pages, loaded only when a route needs them, so a console built with
// VITE_SEMA_REALTIME_CONSOLE off (the default) never downloads them.
import { lazy, Suspense, type ComponentType, type LazyExoticComponent } from "react";
import { Skeleton } from "../../components/ui";

function deferred(load: () => Promise<ComponentType>): () => React.JSX.Element {
  const Page: LazyExoticComponent<ComponentType> = lazy(async () => ({ default: await load() }));
  return function Deferred() {
    return (
      <Suspense fallback={<Skeleton width={260} height={28} />}>
        <Page />
      </Suspense>
    );
  };
}

const routes = () => import("./RealtimeRoutes");
export const Explore = deferred(async () => (await routes()).Explore);
export const ExploreModel = deferred(async () => (await routes()).ExploreModel);
export const GoModel = deferred(async () => (await routes()).GoModel);
export const OrgCatalog = deferred(async () => (await routes()).OrgCatalog);
export const OrgModelPage = deferred(async () => (await routes()).OrgModelPage);
export const DeployDedicated = deferred(async () => (await import("./DeployDedicated")).DeployDedicated);
export const TestMode = deferred(async () => (await import("./TestMode")).TestMode);
export const AppPlayground = deferred(async () => (await import("./AppPlayground")).AppPlayground);
