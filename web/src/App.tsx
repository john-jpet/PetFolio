import { useEffect, useRef, useState, useCallback } from "react";
import { useQuery } from "@tanstack/react-query";
import { api } from "./api";
import { GraphView } from "./components/GraphView";
import { ChatView } from "./components/ChatView";
import { Dashboard } from "./components/Dashboard";

/** Empty string is the "whole portfolio" scope. */
const ALL = "";

const TABS = ["ask", "graph", "dashboard"] as const;
type Tab = (typeof TABS)[number];

const TAB_LABELS: Record<Tab, string> = {
  ask: "Ask",
  graph: "Graph",
  dashboard: "Dashboard",
};

export default function App() {
  // Empty until the repository list arrives, then pinned to a real repository:
  // two of the three tabs are single-repository by nature, so opening on the
  // portfolio would leave both of them asking the user to pick something.
  const [scope, setScope] = useState<string>(ALL);
  const [tab, setTab] = useState<Tab>("ask");
  const [selected, setSelected] = useState<string | null>(null);
  const [highlighted, setHighlighted] = useState<string[]>([]);
  // Every layer is on by default: the whole portfolio graph is small enough to
  // fetch at once, and starting empty made the view look broken.
  const [layers, setLayers] = useState({
    symbols: true,
    docs: true,
    external: true,
  });
  // The graph is mounted on first visit to its tab and then kept mounted, so
  // switching tabs does not throw away a layout that took seconds to settle —
  // or the pan and zoom the user set up. Mounting it hidden from the start
  // would instead build the network in a zero-width container.
  const [graphMounted, setGraphMounted] = useState(false);

  const repos = useQuery({
    queryKey: ["repositories"],
    queryFn: api.listRepositories,
  });

  const repoList = repos.data?.repositories ?? [];
  const scoped = scope ? repoList.find((r) => r.id === scope) : undefined;

  const status = useQuery({
    queryKey: ["sync-status", scope],
    queryFn: () => api.syncStatus(scope),
    enabled: !!scope,
    // Poll while a sync is in flight so the status view reflects reality
    // (spec §23.7 requires stale state to be visible).
    refetchInterval: (q) =>
      q.state.data &&
      ["syncing", "cloning", "sync_queued"].includes(q.state.data.status)
        ? 2000
        : false,
  });

  // Keyed on the indexed commit so a completed sync invalidates the drawing
  // rather than leaving a graph from the previous commit on screen.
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
    // Only fetched once the Graph tab has been opened, and only for a single
    // repository: it is by far the heaviest request, and the portfolio-wide
    // topology is no longer drawn.
    enabled: graphMounted && !!scope,
  });

  useEffect(() => {
    if (tab === "graph") setGraphMounted(true);
  }, [tab]);

  // Pick a repository once, the first time the list arrives.
  //
  // Guarded by a ref rather than by `scope === ALL`: react-query refetches the
  // list on window focus, and without the guard that would snap the scope back
  // to a repository every time, silently undoing a deliberate switch to the
  // portfolio view.
  const defaultedScope = useRef(false);
  useEffect(() => {
    if (defaultedScope.current || repoList.length === 0) return;
    defaultedScope.current = true;
    setScope(repoList[0].id);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [repos.data]);

  const onSelect = useCallback((id: string, label: string) => {
    setSelected(`${label} (${id.slice(0, 28)}…)`);
  }, []);

  // Clicking a citation in Ask means "show me this in the graph", which now
  // lives behind another tab. Without this the citation link would quietly do
  // nothing visible.
  const onFocusCitation = useCallback(() => setTab("graph"), []);

  useEffect(() => {
    document.title = scoped ? `PetFolio — ${scoped.name}` : "PetFolio";
  }, [scoped]);

  if (repos.isLoading) return <div className="boot">Loading…</div>;
  if (repos.error)
    return (
      <div className="boot error">Cannot reach the API: {String(repos.error)}</div>
    );
  if (repoList.length === 0)
    return (
      <div className="boot">
        No repository registered. POST to <code>/api/v1/repositories</code> to add one.
      </div>
    );

  const s = status.data;

  return (
    <div className="app">
      <header>
        <h1>PetFolio</h1>
        <span className="tagline">
          A living knowledge graph of your engineering portfolio
        </span>

        <div className="scope">
          <label htmlFor="scope-select">scope</label>
          <select
            id="scope-select"
            value={scope}
            onChange={(e) => {
              setScope(e.target.value);
              setHighlighted([]);
              setSelected(null);
            }}
          >
            <option value={ALL}>
              All repositories ({repoList.length}) — dashboard only
            </option>
            {repoList.map((r) => (
              <option key={r.id} value={r.id}>
                {r.owner}/{r.name}
              </option>
            ))}
          </select>
        </div>
      </header>

      <section className="statusbar">
        {scoped ? (
          <>
            <div>
              <strong>
                {scoped.owner}/{scoped.name}
              </strong>
              <span className="muted">
                {" "}
                · branch {s?.indexed_branch ?? scoped.indexed_branch}
              </span>
            </div>
            <div>
              <span className={`badge ${s?.status === "ready" ? "ok" : "warn"}`}>
                {s?.status ?? scoped.status}
              </span>
              {s?.behind && <span className="badge danger">behind target</span>}
              {s?.rebuild_required && (
                <span className="badge danger">rebuild required</span>
              )}
              <span className="badge">
                indexed @{s?.indexed_commit?.slice(0, 8) ?? "none"}
              </span>
            </div>
            {s?.last_error && (
              <div className="error">last error: {s.last_error}</div>
            )}
          </>
        ) : (
          <div>
            <strong>Whole portfolio</strong>
            <span className="muted">
              {" "}
              · {repoList.length} repositories · Dashboard shows the totals;
              pick a repository above to explore its graph or ask questions
            </span>
          </div>
        )}
      </section>

      <nav className="tabs" role="tablist" aria-label="Views">
        {TABS.map((t) => (
          <button
            key={t}
            role="tab"
            id={`tab-${t}`}
            aria-selected={tab === t}
            aria-controls={`panel-${t}`}
            className={tab === t ? "tab active" : "tab"}
            onClick={() => setTab(t)}
          >
            {TAB_LABELS[t]}
          </button>
        ))}
      </nav>

      <main>
        <div
          className="pane chat-pane"
          role="tabpanel"
          id="panel-ask"
          aria-labelledby="tab-ask"
          hidden={tab !== "ask"}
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
            // Retrieval is scoped to one repository end to end — search,
            // traversal and citation validation all key on it — so asking
            // across the whole portfolio is not something the engine can
            // honestly answer yet. Say so rather than silently picking one.
            <div className="muted pad">
              Questions are answered against a single repository's graph. Choose
              one from the scope selector above to ask.
            </div>
          )}
        </div>

        {/* Kept in the tree once mounted; `hidden` only stops it being shown. */}
        {graphMounted && (
          <div
            className="pane graph-pane"
            role="tabpanel"
            id="panel-graph"
            aria-labelledby="tab-graph"
            hidden={tab !== "graph"}
          >
            <div className="pane-head">
              <span className="muted">
                {scoped ? `${scoped.name} graph` : "No repository selected"}
              </span>
              {/* The toggles filter a drawing; with nothing drawn they would
                  be controls that do nothing. */}
              <span className="layer-toggles" hidden={!scope}>
                {(
                  [
                    ["symbols", "symbols"],
                    ["docs", "docs"],
                    ["external", "deps"],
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
            {!scope ? (
              // Drawing all ten repositories at once produced a single dense
              // mass rather than a portfolio: the clusters were there, but
              // nothing in it could be read. One repository at a time is the
              // scale this view is legible at.
              <div className="muted pad">
                The graph is explored one repository at a time. Choose one from
                the scope selector above.
                <br />
                <span className="hint-small">
                  Portfolio-wide totals live in the Dashboard.
                </span>
              </div>
            ) : (
              <>
                {topology.isLoading && (
                  <div className="muted">Loading graph…</div>
                )}
                {topology.error && (
                  <div className="error">{String(topology.error)}</div>
                )}
                {topology.data && (
                  <GraphView
                    projection={topology.data}
                    highlighted={highlighted}
                    onSelect={onSelect}
                  />
                )}
                {selected && (
                  <div className="selected">selected: {selected}</div>
                )}
              </>
            )}
          </div>
        )}

        <div
          className="pane dashboard-pane"
          role="tabpanel"
          id="panel-dashboard"
          aria-labelledby="tab-dashboard"
          hidden={tab !== "dashboard"}
        >
          {tab === "dashboard" && (
            <Dashboard
              repositoryId={scope || undefined}
              indexedCommit={status.data?.indexed_commit}
            />
          )}
        </div>
      </main>
    </div>
  );
}
