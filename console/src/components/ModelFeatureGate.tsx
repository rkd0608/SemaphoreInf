import { Outlet } from "react-router";
import { useCapabilities } from "../api/hooks";
import { Blocked } from "../pages/Gate";
import { useOrg } from "./Shell";
import { Skeleton } from "./ui";

export function ModelFeatureGate() {
  const { org } = useOrg();
  const state = useCapabilities(org.id);
  if (state.isPending) return <Skeleton width={180} height={18} />;
  if (state.isError) return <Blocked title="Available features could not be loaded" error={state.error} retry={() => void state.refetch()} />;
  if (!state.data.model_apis) return <Blocked title="Model APIs are not available here">Models and prepaid billing are not enabled on this deployment. Contact your organization administrator.</Blocked>;
  return <Outlet context={{ org }} />;
}
