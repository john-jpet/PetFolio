import { useEffect, useState, useCallback } from "react";
import { useQuery } from "@tanstack/react-query";
import { api } from "./api";
import { GraphView } from "./components/GraphView";
import { ChatView } from "./components/ChatView";
import { Dashboard } from "./components/Dashboard";

const TABS = ["ask", "graph", "dashboard"] as const;
type Tab = (typeof TABS)[number];

const TAB_LABELS: Record<Tab, string> = {
  ask: "Ask",
  graph: "Graph",
  dashboard: "Dashboard",
};

export default function App() {
  const [selected, setSelected] = useState<string | null>(null);
  const [highlighted, setHighlighted] = useState<string[]>([]);
  const [tab, setTab] = useState<Tab>("ask");

  const repos = useQuery({
    queryKey: ["repositories"],
    queryFn: api.listRepositories,
  });

  const repoId = repos.data?.repositories?.[0]?.id;

  const status = useQuery({
    queryKey: ["sync-status", repoId],
    queryFn: () => api.syncStatus(repoId!),
    enabled: !!repoId,
    // Poll while a sync is in flight so the status view reflects reality
    // (spec §23.7 requires stale state to be visible).
    refetchInterval: (q) =>
      q.state.data && ["syncing", "cloning", "sync_queued"].includes(q.state.data.status)
        ? 2000
        : false,
  });

  const stats = useQuery({
    queryKey: ["graph-stats", repoId, status.data?.indexed_commit],
    queryFn: () => api.graphStats(repoId!),
    enabled: !!repoId,
  });

  // The whole repository graph, not just its roots: the graph is the product,
  // and making the user double-click their way to it hid most of it.
  const repoGraph = useQuery({
    queryKey: ["repository-graph", repoId, status.data?.indexed_commit],
    queryFn: () => api.repositoryView(repoId!),
    enabled: !!repoId,
  });

  const onSelect = useCallback((id: string, label: string) => {
    setSelected(`${label} (${id.slice(0, 24)}…)`);
  }, []);

  // Clicking a citation in Ask means "show me this in the graph", which now
  // lives behind another tab. Without this the citation link would quietly do
  // nothing visible.
  const onFocusCitation = useCallback(() => setTab("graph"), []);

  // The graph is mounted on first visit to its tab and then kept mounted, so
  // switching tabs does not throw away a layout that took seconds to settle —
  // or the pan and zoom the user set up. Mounting it hidden from the start
  // would instead build the network in a zero-width container.
  const [graphMounted, setGraphMounted] = useState(false);
  useEffect(() => {
    if (tab === "graph") setGraphMounted(true);
  }, [tab]);

  useEffect(() => {
    document.title = repos.data?.repositories?.[0]
      ? `PetFolio — ${repos.data.repositories[0].owner}/${repos.data.repositories[0].name}`
      : "PetFolio";
  }, [repos.data]);

  if (repos.isLoading) return <div className="boot">Loading…</div>;
  if (repos.error)
    return (
      <div className="boot error">
        Cannot reach the API: {String(repos.error)}
      </div>
    );
  if (!repoId)
    return (
      <div className="boot">
        No repository registered. POST to <code>/api/v1/repositories</code> to add one.
      </div>
    );

  const s = status.data;
  const g = stats.data?.graph;

  return (
    <div className="app">
      <header>
        <h1>PetFolio</h1>
        <span className="tagline">
          A living knowledge graph of your engineering portfolio
        </span>
      </header>

      <section className="statusbar">
        <div>
          <strong>{s?.repository ?? "…"}</strong>
          <span className="muted"> · branch {s?.indexed_branch}</span>
        </div>
        <div>
          <span className={`badge ${s?.status === "ready" ? "ok" : "warn"}`}>
            {s?.status ?? "…"}
          </span>
          {s?.behind && <span className="badge danger">behind target</span>}
          {s?.rebuild_required && (
            <span className="badge danger">rebuild required</span>
          )}
          <span className="badge">
            indexed @{s?.indexed_commit?.slice(0, 8) ?? "none"}
          </span>
        </div>
        {g && (
          <div className="counts">
            <span>{g.files} files</span>
            <span>{g.symbols} symbols</span>
            <span>{g.calls} calls</span>
            <span>{g.commits} commits</span>
          </div>
        )}
        {s?.last_error && <div className="error">last error: {s.last_error}</div>}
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
          <ChatView
            repositoryId={repoId}
            onCitationsChange={setHighlighted}
            onFocusCitation={onFocusCitation}
          />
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
            {repoGraph.isLoading && <div className="muted">Loading graph…</div>}
            {repoGraph.error && (
              <div className="error">{String(repoGraph.error)}</div>
            )}
            {repoGraph.data && (
              <GraphView
                projection={repoGraph.data}
                highlighted={highlighted}
                onSelect={onSelect}
              />
            )}
            {selected && <div className="selected">selected: {selected}</div>}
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
              repositoryId={repoId}
              indexedCommit={status.data?.indexed_commit}
            />
          )}
        </div>
      </main>
    </div>
  );
}
