import { useEffect, useRef, useState } from "react";
import { REALTIME_CONSOLE } from "../lib/realtime/flags";
import { NavLink, Outlet, useLocation, useNavigate, useOutletContext } from "react-router";
import { signOut, useApps, useIdentity, useCapabilities } from "../api/hooks";
import { isDemo } from "../api/runtime";
import type { Organization } from "../api/schemas";
import { can } from "../lib/permissions";
import { useTheme } from "../lib/theme";
import { errorText } from "./ui";
import { BrandMark, Icon, type IconName } from "./Icon";

export interface OrgContext {
  readonly org: Organization;
}
export const useOrg = (): OrgContext => useOutletContext<OrgContext>();

interface NavItem {
  readonly to: string;
  readonly label: string;
  readonly icon: IconName;
  readonly end?: boolean;
  /** A short tag after the label, such as "New". */
  readonly tag?: string;
}
const WORK: readonly NavItem[] = [
  { to: "", label: "Overview", icon: "overview", end: true },
  { to: "apps", label: "Apps", icon: "apps" },
  { to: "models", label: "Models", icon: "models", tag: "New" },
  ...(REALTIME_CONSOLE
    ? ([
        { to: "catalog", label: "Realtime", icon: "mic", tag: "Preview" },
        { to: "test-mode", label: "Test mode", icon: "code" },
      ] as const)
    : []),
  { to: "usage", label: "Usage", icon: "usage" },
];
const MANAGE: readonly NavItem[] = [
  { to: "team", label: "Team", icon: "team" },
  { to: "keys", label: "API keys", icon: "key" },
  { to: "billing", label: "Billing", icon: "billing" },
  { to: "audit", label: "Audit log", icon: "audit" },
  { to: "settings", label: "Settings", icon: "settings" },
];

function OrgSwitcher({ org, orgs }: { org: Organization; orgs: readonly Organization[] }) {
  const [open, setOpen] = useState(false);
  const ref = useRef<HTMLDivElement>(null);
  const navigate = useNavigate();
  useEffect(() => {
    if (!open) return;
    const close = (e: MouseEvent | KeyboardEvent) => {
      if (e instanceof KeyboardEvent ? e.key === "Escape" : !ref.current?.contains(e.target as Node)) setOpen(false);
    };
    document.addEventListener("mousedown", close);
    document.addEventListener("keydown", close);
    return () => {
      document.removeEventListener("mousedown", close);
      document.removeEventListener("keydown", close);
    };
  }, [open]);
  return (
    <div className="org-switch" ref={ref}>
      <button className="org-button" type="button" aria-haspopup="menu" aria-expanded={open} onClick={() => setOpen((v) => !v)}>
        <span className="org-avatar">{org.name.charAt(0).toUpperCase()}</span>
        <span className="org-meta">
          <strong>{org.name}</strong>
          <span>{org.role}</span>
        </span>
        <Icon name="chevron" size={15} />
      </button>
      {open && (
        <div className="menu" role="menu">
          {orgs.map((o) => (
            <button
              key={o.id}
              className="menu-item"
              role="menuitem"
              type="button"
              aria-current={o.id === org.id}
              onClick={() => {
                setOpen(false);
                navigate(`/${o.id}`);
              }}
            >
              <span className="org-avatar">{o.name.charAt(0).toUpperCase()}</span>
              <span className="org-meta">
                <strong>{o.name}</strong>
                <span>{o.role}</span>
              </span>
              {o.id === org.id && <Icon name="check" size={15} />}
            </button>
          ))}
        </div>
      )}
    </div>
  );
}

export function Shell({ org, orgs }: { org: Organization; orgs: readonly Organization[] }) {
  const [navOpen, setNavOpen] = useState(false);
  const [theme, toggleTheme] = useTheme();
  const identity = useIdentity();
  const apps = useApps(org.id);
  const location = useLocation();
  useEffect(() => setNavOpen(false), [location.pathname]);
  const link = (item: NavItem, count?: number) => (
    <NavLink key={item.to} to={`/${org.id}/${item.to}`} end={item.end} className={({ isActive }) => `nav-link${isActive ? " active" : ""}`}>
      <Icon name={item.icon} />
      {item.label}
      {count !== undefined && <span className="nav-count">{count}</span>}
      {item.tag !== undefined && <span className="nav-tag">{item.tag}</span>}
    </NavLink>
  );
  const capabilities = useCapabilities(org.id);
  const [logoutError, setLogoutError] = useState<string>();
  const [loggingOut, setLoggingOut] = useState(false);
  const logout = async () => {
    setLogoutError(undefined);
    setLoggingOut(true);
    try {
      await signOut();
      window.location.assign("/");
    } catch (error) {
      setLogoutError(errorText(error));
    } finally {
      setLoggingOut(false);
    }
  };
  const who = identity.data?.email ?? (isDemo ? "Demo user" : "Local credential");

  return (
    <div className="shell" data-nav={navOpen ? "open" : "closed"}>
      <aside className="sidebar" aria-label="Primary">
        <div className="brand">
          <BrandMark />
          <span className="brand-name">Semafore</span>
          <span className="brand-tag">Console</span>
        </div>
        <OrgSwitcher org={org} orgs={orgs} />
        <nav className="nav">
          <div className="nav-label">Run</div>
          {WORK.filter((item)=>item.to!=="models"||capabilities.data?.model_apis===true).map((item) => link(item, item.to === "apps" ? apps.data?.length : undefined))}
          <div className="nav-label">Manage</div>
          {MANAGE.filter((item) => (item.to!=="billing"||capabilities.data?.model_apis===true) && (item.to === "settings" || item.to === "billing" || can(org.role, "manage"))).map((item) => link(item))}
        </nav>
        <div className="sidebar-foot">
 {logoutError && <p role="alert">Sign out failed. You are still signed in. {logoutError} Retry sign out.</p>}
          {isDemo && (
            <div className="demo-note">
              <strong>Demo data.</strong> Nothing here is real, and changes reset on reload.
            </div>
          )}
          <div className="who">
            <span className="org-avatar" style={{ borderRadius: "50%" }}>
              {who.charAt(0).toUpperCase()}
            </span>
            <span className="who-text" title={who}>
              {who}
            </span>
            <button className="btn btn-ghost btn-icon" type="button" onClick={toggleTheme} aria-label={`Switch to ${theme === "dark" ? "light" : "dark"} theme`}>
              <Icon name={theme === "dark" ? "sun" : "moon"} />
            </button>
            {identity.data && !isDemo && (
              <button className="btn btn-ghost btn-icon" type="button" aria-label="Sign out" disabled={loggingOut} onClick={() => void logout()}>
                <Icon name="out" />
              </button>
            )}
          </div>
        </div>
      </aside>
      {navOpen && <button className="scrim" type="button" aria-label="Close menu" onClick={() => setNavOpen(false)} />}
      <div className="main">
        <div className="topbar">
          <button className="btn btn-ghost btn-icon" type="button" aria-label="Open menu" onClick={() => setNavOpen(true)}>
            <Icon name="menu" size={18} />
          </button>
          <BrandMark />
          <span className="brand-name">Semafore</span>
        </div>
        <main className="page" key={location.pathname.split("/").slice(0, 4).join("/")}>
          {org.state !== "active" && (
            <div style={{ marginBottom: 18 }} className="notice" data-tone="warn">
              <Icon name="alert" />
              <div>
                <strong>This organization is {org.state}.</strong> New sessions and changes are refused while it winds down.
              </div>
            </div>
          )}
          <Outlet context={{ org } satisfies OrgContext} />
        </main>
      </div>
    </div>
  );
}
