import { useQuery } from "@tanstack/react-query";
import { api, type TypeCount } from "../api";

interface Props {
  repositoryId: string;
  /** Invalidates the census when a new commit is indexed. */
  indexedCommit?: string | null;
}

/**
 * A ranked list of one type and its count.
 *
 * Bar length encodes one measure — how many — so every bar carries the same
 * hue. Shading each bar by its own value would double-encode length as colour
 * and spend the only free channel on information the length already shows.
 * Bars are scaled against the largest row rather than the total, or everything
 * below the top type would collapse into a sliver.
 */
function TypeTable({
  caption,
  rows,
  total,
  unit,
}: {
  caption: string;
  rows: TypeCount[];
  total: number;
  unit: string;
}) {
  if (rows.length === 0) {
    return (
      <section className="type-table">
        <h3>{caption}</h3>
        <p className="muted">No {unit} in scope yet.</p>
      </section>
    );
  }

  const max = Math.max(...rows.map((r) => r.count), 1);

  return (
    <section className="type-table">
      <h3>
        {caption} <span className="muted">({rows.length})</span>
      </h3>
      <table>
        <caption className="sr-only">
          {caption}: each row is a type and how many are in scope.
        </caption>
        <thead>
          <tr>
            <th scope="col">Type</th>
            <th scope="col" className="num">
              Count
            </th>
          </tr>
        </thead>
        <tbody>
          {rows.map((r) => {
            const share = total > 0 ? (r.count / total) * 100 : 0;
            return (
              <tr key={r.type}>
                <th scope="row">
                  <span className="type-name">{r.type}</span>
                  {r.shared && (
                    <span
                      className="badge shared"
                      title="Not owned by this repository — shared with every repository that references it, and counted for each."
                    >
                      shared
                    </span>
                  )}
                </th>
                <td className="num">
                  <div
                    className="bar-cell"
                    title={`${r.type}: ${r.count.toLocaleString()} (${share.toFixed(1)}% of ${unit})`}
                  >
                    <span
                      className="bar"
                      style={{ width: `${(r.count / max) * 100}%` }}
                    />
                    <span className="bar-value">{r.count.toLocaleString()}</span>
                  </div>
                </td>
              </tr>
            );
          })}
        </tbody>
      </table>
    </section>
  );
}

/** A total is one number. A one-bar chart of it would say nothing extra. */
function StatTile({ label, value }: { label: string; value: number }) {
  return (
    <div className="tile">
      <div className="tile-value">{value.toLocaleString()}</div>
      <div className="tile-label">{label}</div>
    </div>
  );
}

export function Dashboard({ repositoryId, indexedCommit }: Props) {
  const inventory = useQuery({
    queryKey: ["graph-inventory", repositoryId, indexedCommit],
    queryFn: () => api.graphInventory(repositoryId),
    enabled: !!repositoryId,
  });

  if (inventory.isLoading) {
    return <div className="muted">Counting the graph…</div>;
  }
  if (inventory.error) {
    return <div className="error">{String(inventory.error)}</div>;
  }
  const inv = inventory.data;
  if (!inv) return null;

  return (
    <div className="dashboard">
      <p className="scope-note">
        Everything below is scoped to <strong>{inv.scope}</strong>
        {inv.indexed_commit && (
          <> at commit {inv.indexed_commit.slice(0, 8)}</>
        )}
        . Other repositories are not counted.
      </p>

      <div className="tiles">
        <StatTile label="Nodes" value={inv.total_nodes} />
        <StatTile label="Edges" value={inv.total_edges} />
        <StatTile label="Node types" value={inv.node_types.length} />
        <StatTile label="Edge types" value={inv.edge_types.length} />
      </div>

      <TypeTable
        caption="Node types"
        rows={inv.node_types}
        total={inv.total_nodes}
        unit="nodes"
      />
      <TypeTable
        caption="Edge types"
        rows={inv.edge_types}
        total={inv.total_edges}
        unit="edges"
      />
    </div>
  );
}
