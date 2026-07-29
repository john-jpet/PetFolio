import { useQuery } from "@tanstack/react-query";
import { api, type TypeCount } from "../api";

interface Props {
  /** Undefined means the whole portfolio. */
  repositoryId?: string;
  /** Invalidates the census when a new commit is indexed. */
  indexedCommit?: string | null;
}

/** Layer order follows the spec's graph layers, densest first. */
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

/** A total is one number. A one-bar chart of it would say nothing extra. */
function StatTile({
  label,
  value,
  note,
}: {
  label: string;
  value: number;
  note?: string;
}) {
  return (
    <div className="tile">
      <div className="tile-value">{value.toLocaleString()}</div>
      <div className="tile-label">{label}</div>
      {note && <div className="tile-note">{note}</div>}
    </div>
  );
}

/**
 * Types grouped by graph layer, each row a type and how many are in scope.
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
  unit,
}: {
  caption: string;
  rows: TypeCount[];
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

  // One scale across every layer, so a bar means the same thing throughout.
  const max = Math.max(...rows.map((r) => r.count), 1);

  return (
    <section className="type-table">
      <h3>
        {caption}{" "}
        <span className="muted">({rows.filter((r) => r.count > 0).length})</span>
      </h3>
      {byLayer(rows).map(([layer, list]) => (
        <div key={layer} className="type-group">
          <h4>{layer}</h4>
          <table>
            <caption className="sr-only">
              {caption}, {layer} layer: each row is a type, how many are in
              scope, and what it represents.
            </caption>
            <thead>
              <tr>
                <th scope="col">Type</th>
                <th scope="col" className="num">
                  Count
                </th>
                <th scope="col">Meaning</th>
              </tr>
            </thead>
            <tbody>
              {list.map((r) => (
                <tr key={r.name} className={r.count === 0 ? "empty" : ""}>
                  <th scope="row">
                    <span className="type-name">{r.name}</span>
                    {r.shared && (
                      <span
                        className="badge shared"
                        title="Not owned by this repository — shared with every repository that references it, and counted for each."
                      >
                        shared
                      </span>
                    )}
                    {!r.primary && (
                      <span
                        className="badge secondary"
                        title="A secondary label: these nodes also carry :Symbol, so they appear under both. They are still one node each."
                      >
                        + :Symbol
                      </span>
                    )}
                  </th>
                  <td className="num">
                    <div className="bar-cell">
                      <span
                        className="bar"
                        style={{ width: `${(r.count / max) * 100}%` }}
                      />
                      <span className="bar-value">
                        {r.count.toLocaleString()}
                      </span>
                    </div>
                  </td>
                  <td className="tdesc">{r.description}</td>
                </tr>
              ))}
            </tbody>
          </table>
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

  if (schema.isLoading) return <div className="muted">Counting the graph…</div>;
  if (schema.error) return <div className="error">{String(schema.error)}</div>;
  if (!schema.data) return null;

  const d = schema.data;
  const secondary = d.label_assignments - d.distinct_nodes;

  return (
    <div className="dashboard">
      <p className="scope-note">
        Everything below is scoped to{" "}
        <strong>
          {repositoryId ? d.scope : `all ${summary.data?.count ?? ""} repositories`}
        </strong>
        {repositoryId && indexedCommit && (
          <> at commit {indexedCommit.slice(0, 8)}</>
        )}
        .
      </p>

      <div className="tiles">
        <StatTile label="Nodes" value={d.distinct_nodes} />
        <StatTile label="Edges" value={d.total_edges} />
        <StatTile
          label="Label assignments"
          value={d.label_assignments}
          note={secondary > 0 ? `${secondary.toLocaleString()} second labels` : undefined}
        />
        <StatTile
          label="Node types"
          value={d.node_types.filter((t) => t.count > 0).length}
        />
        <StatTile
          label="Edge types"
          value={d.edge_types.filter((t) => t.count > 0).length}
        />
      </div>

      {secondary > 0 && (
        <p className="note">
          The node counts below sum to {d.label_assignments.toLocaleString()},
          not {d.distinct_nodes.toLocaleString()}, because every symbol carries
          two labels — the generic <code>:Symbol</code> plus its specific kind
          (<code>:Function</code>, <code>:Struct</code>, …). That accounts for
          the {secondary.toLocaleString()} extra assignments. A function is one
          node, listed under both.
        </p>
      )}

      <div className="dash-cols">
        <TypeTable caption="Node types" rows={d.node_types} unit="nodes" />
        <TypeTable caption="Edge types" rows={d.edge_types} unit="edges" />
      </div>

      {summary.data && summary.data.repositories.length > 0 && (
        <section className="repo-table-wrap">
          <h3>
            Repositories <span className="muted">({summary.data.count})</span>
          </h3>
          <table className="repo-table">
            <thead>
              <tr>
                <th scope="col">Repository</th>
                <th scope="col" className="num">
                  Files
                </th>
                <th scope="col" className="num">
                  Symbols
                </th>
                <th scope="col" className="num">
                  Calls
                </th>
                <th scope="col">Languages</th>
              </tr>
            </thead>
            <tbody>
              {summary.data.repositories.map((r) => (
                <tr key={r.repository_id}>
                  <th scope="row">{r.name}</th>
                  <td className="num">{r.files}</td>
                  <td className="num">{r.symbols}</td>
                  <td className="num">{r.calls}</td>
                  <td className="langs">
                    {Object.entries(r.languages ?? {})
                      .sort((a, b) => b[1] - a[1])
                      .map(([lang, n]) => (
                        <span key={lang} className="chip-static">
                          {lang} {n}
                        </span>
                      ))}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </section>
      )}
    </div>
  );
}
