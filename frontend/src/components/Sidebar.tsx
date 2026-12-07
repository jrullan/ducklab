import type { EngineClient, Project, Run } from "../api/client";
import { coordinatorStatus } from "./Coordinator";
import { StatusChip } from "./StatusChip";
import { AppControl } from "./AppControl";
import { routeHref, type Route } from "../app/routes";
import { AutopilotControl } from "./GuidePanel";
import { useConsultant } from "../store/consultant";
import { useRuns } from "../store/runs";
import { CONSULTANT_SHORTCUT } from "./ConsultantPane";

export type SidebarZone = {
  label: string;
  testid: string;
  home: Route;
  members: Route["name"][];
};

type SubnavItem = { label: string; route: Route };

export function Sidebar({
  route,
  zones,
  configMembers,
  subnav,
  project,
  projects,
  projectId,
  coordinator,
  onProject,
  client,
  waitingCount,
  connection,
  update,
}: {
  route: Route;
  zones: SidebarZone[];
  configMembers: Route["name"][];
  subnav: Record<string, SubnavItem[]>;
  project?: Project;
  projects: Project[];
  projectId: string;
  coordinator?: Run;
  onProject: (id: string) => void;
  client: EngineClient | null;
  waitingCount: number;
  connection: "open" | "connecting" | "reconnecting" | "closed";
  update?: { version: string; dirty: boolean };
}) {
  const baseBranch = project?.base_branch ?? (typeof project?.config?.base_branch === "string" ? project.config.base_branch : "main");
  const paneOpen = useConsultant((s) => s.open);
  // Conversations waiting for the person's reply: worth a mark on the door
  // while the pane is hidden.
  const waitingChats = useRuns((s) => Object.values(s.runs).filter((r) => r.stage === "chat" && !r.roster?.coordinator && r.status === "paused" && r.pending_kind === "chat").length);
  // Settings is one door; its rooms are deliberately owned by the category
  // menu inside the Settings view, not by a sidebar subnav.
  const hasSettings = configMembers.includes("settings");
  const activeRoom = (r: Route) =>
    r.name === route.name &&
    (r.name !== "board" || ("tab" in r ? r.tab : undefined) === ("tab" in route ? route.tab : undefined));
  return (
    <aside className="relative flex h-full w-64 shrink-0 flex-col border-r border-hairline bg-page px-4 py-5" data-testid="sidebar">
      <div className="mt-1 border-b border-hairline pb-4" data-testid="active-project">
        {projects.length > 0 && (
          <select aria-label="Project" data-testid="project-select" className="w-full rounded border border-hairline bg-page px-2 py-1 text-sm text-ink" value={projectId} onChange={(e) => onProject(e.target.value)}>
            {projects.map((p) => <option key={p.id} value={p.id}>{(p.name || p.id) + (p.missing ? " (missing)" : "")}</option>)}
          </select>
        )}
        {project?.branch && project.branch !== baseBranch && (
          <div className="mt-2 truncate text-xs text-ink-muted">on branch {project.branch} — not the base</div>
        )}
        {/* Every new project starts from the guided form, not only the
            first (the folder form stays in Settings for existing code). */}
        <a href={routeHref({ name: "new-project" })} data-testid="sidebar-new-project" className={`mt-2 block text-xs ${route.name === "new-project" ? "text-ink" : "text-ink-muted hover:text-ink"}`}>
          + New project
        </a>
      </div>
      <nav className="mt-4 flex flex-col gap-1" aria-label="Primary navigation">
        {projectId && <a href={routeHref({ name: "coordinator" })} aria-current={route.name === "coordinator" ? "page" : undefined}
          className="mb-2 block rounded border border-hairline bg-surface px-3 py-2 hover:bg-surface2" data-testid="nav-coordinator">
          <span className="block font-medium">Coordinator</span>
          {coordinator && <span className="block text-xs text-ink-secondary">{coordinatorStatus(coordinator)}</span>}
        </a>}
        {zones.map((z) => {
          const rooms = z.label === "Config" ? undefined : subnav[z.label];
          return <div key={z.label}>
            <a href={routeHref(z.home)} data-testid={z.testid} className={`block rounded px-2 py-1.5 ${z.members.includes(route.name) ? "bg-surface2 text-ink" : "text-ink-muted"}`}>
              {z.label}{z.label === "Now" && waitingCount > 0 && <span className="ml-1 text-serious" data-testid="nav-badge">● {waitingCount}</span>}
            </a>
            {rooms && <nav className="mt-1 flex flex-col gap-1 border-l border-hairline pl-3 text-sm" data-testid={`subnav-${z.label.toLowerCase()}`}>
              {rooms.map((r) => <a key={r.label} href={routeHref(r.route)} aria-current={activeRoom(r.route) ? "page" : undefined} data-testid={`subnav-${r.label.toLowerCase()}`} className={`rounded py-1 pl-2 transition-colors ${activeRoom(r.route) ? "bg-surface2 font-medium text-ink shadow-[inset_2px_0_0_var(--accent)]" : "text-ink-muted hover:bg-surface2 hover:text-ink"}`}>{r.label}</a>)}
            </nav>}
          </div>;
        })}
      </nav>
      <nav className="mt-auto flex flex-col gap-1 border-t border-hairline pt-4" aria-label="Settings">
        {hasSettings && (
          <a href={routeHref({ name: "settings" })} data-testid="nav-settings" className={`rounded px-2 py-1.5 ${configMembers.includes(route.name) ? "bg-surface2 text-ink" : "text-ink-muted"}`}>Settings</a>
        )}
      </nav>
      {client && projectId && <details className="mt-3 border-t border-hairline pt-3" data-testid="project-controls">
        <summary className="cursor-pointer text-sm text-ink-muted hover:text-ink">Project controls</summary>
        <div className="mt-3"><AppControl key={projectId} client={client} projectId={projectId} /></div>
        <div className="mt-3"><AutopilotControl client={client} projectId={projectId} /></div>
      </details>}
      <footer className="mt-4 flex flex-col gap-1 border-t border-hairline pt-3 text-sm" data-testid="sidebar-footer">
        {/* The consultant's door (B-514). The project chat used to open as an
            inline form in this footer and then take over the content pane;
            the consultant now has its own hideable pane beside every view. */}
        {client && (
          <button
            type="button"
            data-testid="consultant-pane-toggle"
            aria-pressed={paneOpen}
            onClick={() => useConsultant.getState().toggle()}
            title={`${paneOpen ? "Hide" : "Show"} the consultant (${CONSULTANT_SHORTCUT})`}
            className={`flex items-center gap-1 rounded px-2 py-1 text-left ${paneOpen ? "bg-surface2 text-ink" : "text-ink-muted hover:text-ink"}`}
          >
            <span>Consultant — ask how &amp; why</span>
            {waitingChats > 0 && <span className="text-serious" data-testid="consultant-waiting">● {waitingChats}</span>}
            <span className="ml-auto text-xs text-ink-muted">{CONSULTANT_SHORTCUT}</span>
          </button>
        )}
        {update?.dirty ? (
          <span data-testid="engine-source-dirty">engine built from uncommitted sources</span>
        ) : update?.version ? (
          <button
            type="button"
            data-testid="restart-available-update"
            className="text-left text-ink-muted underline"
            onClick={() => void client?.restart("desktop-sidebar-update")}
            aria-label={`update ready — ${update.version} · restart when idle; restarts after the active runs finish — nothing is lost`}
          >
            update ready — {update.version} · restart when idle — restarts after the active runs finish — nothing is lost
          </button>
        ) : null}
        <StatusChip role={connection === "open" ? "good" : connection === "closed" ? "critical" : "warning"} label={connection === "open" ? "engine" : `engine · stream ${connection}`} />
        {waitingCount > 0 && <StatusChip role="serious" label={`${waitingCount} waiting for you`} />}
      </footer>

    </aside>
  );
}
