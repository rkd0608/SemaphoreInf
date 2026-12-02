import { isDemo } from "../api/runtime";
import { BrandMark } from "../components/Icon";
import { LoadError } from "../components/ui";

export function Blocked({ title, error, retry, children }: { title: string; error?: unknown; retry?: () => void; children?: React.ReactNode }) {
  return (
    <div className="gate">
      <div className="card gate-card">
        <BrandMark />
        <h1>{title}</h1>
        {children && <p>{children}</p>}
        {error !== undefined && <LoadError error={error} retry={retry} />}
        {isDemo && <p className="faint">Demo mode is on.</p>}
      </div>
    </div>
  );
}
