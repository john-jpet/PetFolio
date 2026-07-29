import { useQuery } from "@tanstack/react-query";
import { api, type TypeCount } from "../api";

interface Props {
  /** Undefined means the whole portfolio. */
  repositoryId?: string;
  /** Invalidates the census when a new commit is indexed. */
  indexedCommit?: string | null;
}

/** Layers in the order the spec lays the graph out, densest first. */
const LAYER_ORDER = [
  "Repository",
  "Symbol",
  "Semantic Evidence",
  "Engineering History",
  "Portfolio",
  "Structure",
  "Documentation",
  "History",
  "Other",
];

function byLayer(types: TypeCount[]): [string, TypeCount[]][] {
  const groups = new Map<string, TypeCount[]>();
  for (const t of types) {
    groups.set(t.layer, [...(groups.get(t.layer) ?? []), t]);
  }
  return [...groups.entries()].sort(
    (a, b) =>
      (LAYER_ORDER.indexOf(a[0]) + 1 || 99) -
      (LAYER_ORDER.indexOf(b[0]) + 1 || 99),
  );
}

function Stat({ value, label }: { value: number; label: string }) {
  return (
    <div>
      <div className="stat-value">{value.toLocaleString()}</div>
      <div className="stat-label">{label}</div>
    </div>
  );
}

/**
 * One type per row: name, bar, count.
 *
 * What each type means is carried on the row's tooltip rather than in a third
 * column — as prose it tripled the height of the table and turned a scannable
 * census into a wall of text.
 */
function TypeList({ title, rows }: { title: string; rows: TypeCount[] }) {
  const present = rows.filter((r) => r.count > 0);
  const max = Math.max(...present.map((r) => r.count), 1);

  return (
    <section>
      <h2 className="section-title">
        {title} <span className="count">({present.length})</span>
      </h2>
      {byLayer(present).map(([layer, list]) => (
        <div className="type-group" key={layer}>
          <div className="group-label">{layer}</div>
          {list
            .sort((a, b) => b.count - a.count)
            .map((r) => (
              <div className="type-row" key={r.name} title={r.description}>
                <span className="type-name">
                  {r.name}
                  {r.shared && (
                    <span
                      className="shared-mark"
                      title="Referenced, not owned: shared with every repository that reaches it."
                    >
                      shared
                    </span>
                  )}
                </span>
                <span className="type-track">
                  <span
                    className="type-fill"
                    style={{ width: `${(r.count / max) * 100}%` }}
                  />
                </span>
                <span className="type-count">{r.count.toLocaleString()}</span>
              </div>
            ))}
        </div>
      ))}
    </section>
  );
}

export function Dashboard({ repositoryId, indexedCommit }: Props) {
  const schema = useQuery({
    queryKey: ["schema", repositoryId ?? "all", indexedCommit],
    queryFn: () => api.schema(repositoryId),
  });

  const summary = useQuery({
    queryKey: ["summary"],
    queryFn: api.summary,
    enabled: !repositoryId,
  });

  if (schema.isLoading)
    return <div className="empty-state">Counting the graph…</div>;
  if (schema.error)
    return <div className="empty-state error">{String(schema.error)}</div>;
  if (!schema.data) return null;

  const d = schema.data;
  const secondLabels = d.label_assignments - d.distinct_nodes;

  return (
    <div className="column">
      <div className="stats">
        <Stat value={d.distinct_nodes} label="Nodes" />
        <Stat value={d.total_edges} label="Edges" />
        <Stat
          value={d.node_types.filter((t) => t.count > 0).length}
          label="Node types"
        />
        <Stat
          value={d.edge_types.filter((t) => t.count > 0).length}
          label="Edge types"
        />
      </div>

      <div className="dash-cols">
        <TypeList title="Nodes" rows={d.node_types} />
        <TypeList title="Edges" rows={d.edge_types} />
      </div>

      {secondLabels > 0 && (
        // Kept because the sums genuinely do not add up without it, but as one
        // line of small print rather than the paragraph it used to be.
        <p className="footnote">
          Node counts sum to {d.label_assignments.toLocaleString()}, not{" "}
          {d.distinct_nodes.toLocaleString()}: every symbol carries{" "}
          <code>:Symbol</code> plus its specific kind, so it is listed under
          both. One node, two labels.
        </p>
      )}

      {summary.data && summary.data.repositories.length > 0 && (
        <table className="repos-table">
          <thead>
            <tr>
              <th>Repository</th>
              <th className="num">Files</th>
              <th className="num">Symbols</th>
              <th className="num">Calls</th>
              <th>Languages</th>
            </tr>
          </thead>
          <tbody>
            {summary.data.repositories.map((r) => (
              <tr key={r.repository_id}>
                <td>{r.name.replace(/^[^/]+\//, "")}</td>
                <td className="num">{r.files}</td>
                <td className="num">{r.symbols}</td>
                <td className="num">{r.calls}</td>
                <td className="langs">
                  {Object.entries(r.languages ?? {})
                    .sort((a, b) => b[1] - a[1])
                    .map(([lang]) => lang)
                    .join("  ")}
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
    </div>
  );
}
