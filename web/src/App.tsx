import { useEffect, useRef, useState, useCallback } from "react";
import { useQuery } from "@tanstack/react-query";
import { api } from "./api";
import { useTheme } from "./theme";
import { GraphView } from "./components/GraphView";
import { ChatView } from "./components/ChatView";
import { Dashboard } from "./components/Dashboard";

/** Empty string is the whole-portfolio scope, which only the Dashboard uses. */
const ALL = "";

const VIEWS = ["ask", "graph", "dashboard"] as const;
type View = (typeof VIEWS)[number];

const VIEW_LABELS: Record<View, string> = {
  ask: "Ask",
  graph: "Graph",
  dashboard: "Dashboard",
};

// Geometric marks rather than an icon set: three glyphs do not justify a
// dependency, and these read at 15px without needing colour.
const VIEW_ICONS: Record<View, string> = {
  ask: "?",
  graph: "◈",
  dashboard: "▤",
};

export default function App() {
  const [scope, setScope] = useState<string>(ALL);
  const [view, setView] = useState<View>("ask");
  const [selected, setSelected] = useState<string | null>(null);
  const [highlighted, setHighlighted] = useState<string[]>([]);
  const [theme, toggleTheme] = useTheme();
  const [layers, setLayers] = useState({
    symbols: true,
    docs: true,
    external: true,
  });
  // Mounted on first visit to the Graph view and kept mounted afterwards, so
  // switching views does not discard a layout that took seconds to settle.
  const [graphMounted, setGraphMounted] = useState(false);

  const repos = useQuery({
    queryKey: ["repositories"],
    queryFn: api.listRepositories,
  });

  // Per-repository totals drive the sidebar counts as well as the dashboard.
  const summary = useQuery({ queryKey: ["summary"], queryFn: api.summary });

  const repoList = repos.data?.repositories ?? [];
  const scoped = scope ? repoList.find((r) => r.id === scope) : undefined;

  const symbolCounts = new Map(
    (summary.data?.repositories ?? []).map((r) => [r.repository_id, r.symbols]),
  );
  // Largest first: the sidebar doubles as a sense of where the weight is.
  const orderedRepos = [...repoList].sort(
    (a, b) => (symbolCounts.get(b.id) ?? 0) - (symbolCounts.get(a.id) ?? 0),
  );

  const status = useQuery({
    queryKey: ["sync-status", scope],
    queryFn: () => api.syncStatus(scope),
    enabled: !!scope,
    refetchInterval: (q) =>
      q.state.data &&
      ["syncing", "cloning", "sync_queued"].includes(q.state.data.status)
        ? 2000
        : false,
  });

  const topology = useQuery({
    queryKey: [
      "topology",
      scope || "all",
      layers.symbols,
      layers.docs,
      layers.external,
      status.data?.indexed_commit,
    ],
    queryFn: () => api.topology(scope, layers, 4000),
    enabled: graphMounted && !!scope,
  });

  useEffect(() => {
    if (view === "graph") setGraphMounted(true);
  }, [view]);

  // Pick a repository once, the first time the list arrives. Guarded by a ref
  // rather than by the current scope: react-query refetches on window focus,
  // and without the guard that would undo a deliberate switch to the portfolio.
  const defaulted = useRef(false);
  useEffect(() => {
    if (defaulted.current || orderedRepos.length === 0) return;
    // Wait for the totals too: they decide the ordering, so defaulting before
    // they arrive picks whatever the list happened to return first rather than
    // the largest repository.
    if (summary.isLoading) return;
    defaulted.current = true;
    setScope(orderedRepos[0].id);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [repos.data, summary.data, summary.isLoading]);

  const onSelect = useCallback((id: string, label: string) => {
    setSelected(`${label}  ${id.slice(0, 24)}…`);
  }, []);

  // A citation means "show me this in the graph", which lives behind another
  // view; without this the link would appear to do nothing.
  const onFocusCitation = useCallback(() => setView("graph"), []);

  useEffect(() => {
    document.title = scoped ? `${scoped.name} · PetFolio` : "PetFolio";
  }, [scoped]);

  if (repos.isLoading) return <div className="boot">Loading…</div>;
  if (repos.error)
    return <div className="boot error">Cannot reach the API. Is it running?</div>;
  if (repoList.length === 0)
    return (
      <div className="boot">
        No repositories yet. Register one with <code>POST /api/v1/repositories</code>.
      </div>
    );

  const s = status.data;
  const statusTone =
    s?.status === "ready" ? "" : s?.rebuild_required || s?.behind ? "danger" : "warn";

  return (
    <div className="app">
      <aside className="sidebar">
        <div className="brand">
          <span className="brand-name">PetFolio</span>
          <span className="brand-sub">graph</span>
        </div>

        <nav className="nav" aria-label="Views">
          {VIEWS.map((v) => (
            <button
              key={v}
              className={view === v ? "nav-item active" : "nav-item"}
              aria-current={view === v ? "page" : undefined}
              onClick={() => setView(v)}
            >
              <span className="nav-icon" aria-hidden="true">
                {VIEW_ICONS[v]}
              </span>
              {VIEW_LABELS[v]}
            </button>
          ))}
        </nav>

        <div className="rail-label">Repositories</div>
        <div className="repo-list">
          {orderedRepos.map((r) => (
            <button
              key={r.id}
              className={scope === r.id ? "repo-item active" : "repo-item"}
              aria-current={scope === r.id ? "true" : undefined}
              onClick={() => {
                setScope(r.id);
                setHighlighted([]);
                setSelected(null);
              }}
              title={`${r.owner}/${r.name}`}
            >
              <span className="repo-name">{r.name}</span>
              <span className="repo-count">{symbolCounts.get(r.id) ?? "—"}</span>
            </button>
          ))}
          <button
            className={scope === ALL ? "repo-item active" : "repo-item"}
            onClick={() => setScope(ALL)}
            title="Portfolio totals, shown on the Dashboard"
          >
            <span className="repo-name">All repositories</span>
            <span className="repo-count">{repoList.length}</span>
          </button>
        </div>

        <div className="sidebar-foot">
          <button
            className="theme-toggle"
            onClick={toggleTheme}
            aria-label={`Switch to ${theme === "dark" ? "light" : "dark"} theme`}
          >
            <span className="nav-icon" aria-hidden="true">
              {theme === "dark" ? "☾" : "☀"}
            </span>
            {theme === "dark" ? "Dark" : "Light"}
          </button>
        </div>
      </aside>

      <main className="main">
        <header className="context">
          <span className="context-title">
            {scoped ? scoped.name : "All repositories"}
          </span>
          {scoped && (
            <span className="context-meta">
              {s?.indexed_branch ?? scoped.indexed_branch}
              {s?.indexed_commit ? ` · ${s.indexed_commit.slice(0, 7)}` : ""}
            </span>
          )}
          <span className="context-right">
            {scoped && (
              <span className={`status-dot ${statusTone}`}>
                {s?.rebuild_required
                  ? "rebuild required"
                  : s?.behind
                    ? "behind"
                    : (s?.status ?? scoped.status)}
              </span>
            )}
          </span>
        </header>

        <section
          className="view scroll"
          hidden={view !== "ask"}
          aria-label="Ask"
        >
          {scope ? (
            <ChatView
              key={scope}
              repositoryId={scope}
              repositoryName={scoped?.name}
              onCitationsChange={setHighlighted}
              onFocusCitation={onFocusCitation}
            />
          ) : (
            // Retrieval keys on one repository end to end — search, traversal
            // and citation validation all scope to it — so a portfolio-wide
            // question is not something the engine can honestly answer.
            <div className="empty-state">
              Questions are answered against one repository.
              <span className="sub">Pick one from the sidebar.</span>
            </div>
          )}
        </section>

        {graphMounted && (
          <section
            className="view"
            hidden={view !== "graph"}
            aria-label="Graph"
          >
            {!scope ? (
              <div className="empty-state">
                The graph is explored one repository at a time.
                <span className="sub">
                  Portfolio totals live on the Dashboard.
                </span>
              </div>
            ) : (
              <div className="graph-view">
                <div className="graph-bar">
                  <span className="layer-toggles">
                    {(
                      [
                        ["symbols", "Symbols"],
                        ["docs", "Docs"],
                        ["external", "Dependencies"],
                      ] as const
                    ).map(([key, label]) => (
                      <label key={key} className="toggle">
                        <input
                          type="checkbox"
                          checked={layers[key]}
                          onChange={(e) =>
                            setLayers((l) => ({ ...l, [key]: e.target.checked }))
                          }
                        />
                        {label}
                      </label>
                    ))}
                  </span>
                </div>
                {topology.isLoading && (
                  <div className="empty-state">Loading graph…</div>
                )}
                {topology.error && (
                  <div className="empty-state error">
                    {String(topology.error)}
                  </div>
                )}
                {topology.data && (
                  <GraphView
                    projection={topology.data}
                    highlighted={highlighted}
                    onSelect={onSelect}
                    theme={theme}
                  />
                )}
                {selected && <div className="selected">{selected}</div>}
              </div>
            )}
          </section>
        )}

        <section
          className="view scroll"
          hidden={view !== "dashboard"}
          aria-label="Dashboard"
        >
          {view === "dashboard" && (
            <Dashboard
              repositoryId={scope || undefined}
              indexedCommit={status.data?.indexed_commit}
            />
          )}
        </section>
      </main>
    </div>
  );
}
