import type { ReactNode } from "react";
import { Link } from "react-router";
import { consoleHref, isMarketingHost } from "../../lib/hosts";

interface ConsoleLinkProps {
  readonly to: string;
  readonly className?: string;
  readonly children: ReactNode;
}

/** A link into the console: client-side on the console host, a full link from semafore.app. */
export function ConsoleLink({ to, className, children }: ConsoleLinkProps) {
  const host = window.location.hostname;
  if (isMarketingHost(host)) {
    return (
      <a className={className} href={consoleHref(to, host)}>
        {children}
      </a>
    );
  }
  return (
    <Link className={className} to={to}>
      {children}
    </Link>
  );
}
