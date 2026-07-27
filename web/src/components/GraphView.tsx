import { useEffect, useRef, useState } from "react";
import { DataSet } from "vis-data";
import { Network, type Edge, type Node, type Options } from "vis-network";
import { api, type Projection, type ProjectionEdge, type ProjectionNode } from "../api";

interface Props {
  projection: Projection;
  /** Entity IDs to emphasize, e.g. the ones an answer cited. */
  highlighted?: string[];
  onSelect?: (entityId: string, label: string) => void;
}

const BORDER = "#0f172a";
const UNCERTAIN_BORDER = "#f59e0b";
const HIGHLIGHT_BORDER = "#fbbf24";
const LABEL = "#e2e8f0";

/**
 * Node shape encodes entity type. Only vis-network shapes that draw their
 * label outside the node are used, so the label stays legible at small sizes
 * and `size` keeps scaling the glyph itself.
 */
function shapeFor(type: string): string {
  switch (type) {
    case "repository":
      return "star";
    case "package":
    case "directory":
      return "square";
    case "file":
      return "dot";
    case "interface":
      return "diamond";
    case "struct":
    case "class":
      return "hexagon";
    case "method":
      return "triangle";
    case "function":
      return "triangleDown";
    default:
      return "dot";
  }
}

function colorFor(type: string): string {
  switch (type) {
    case "repository":
      return "#1f2937";
    case "package":
    case "directory":
      return "#0369a1";
    case "file":
      return "#0f766e";
    case "interface":
      return "#7c3aed";
    case "struct":
    case "class":
      return "#b45309";
    case "method":
      return "#be123c";
    case "function":
      return "#15803d";
    default:
      return "#475569";
  }
}

function edgeColorFor(type: string, uncertain: boolean): string {
  switch (type) {
    case "CALLS":
      return "#0ea5e9";
    case "IMPLEMENTS":
      return "#a855f7";
    default:
      return uncertain ? "#78716c" : "#475569";
  }
}

function nodeTitle(n: ProjectionNode): string {
  const parts = [`${n.label} · ${n.type}`];
  if (n.path) parts.push(n.path);
  parts.push(`confidence ${n.confidence.toFixed(2)}`);
  if (n.inferred) parts.push("inferred");
  if (n.stale) parts.push("stale");
  return parts.join("\n");
}

function toNode(n: ProjectionNode, highlighted: boolean): Node {
  // Low confidence gets a dashed border in addition to a shape cue, so the
  // signal survives for colour-blind viewers (spec §24.4).
  const uncertain = n.confidence < 0.8;
  const background = colorFor(n.type);
  return {
    id: n.id,
    label: n.label,
    shape: shapeFor(n.type),
    size: 10 + Math.min(14, (n.size ?? 0) / 3),
    borderWidth: highlighted ? 4 : 2,
    borderWidthSelected: highlighted ? 4 : 3,
    color: {
      background,
      border: highlighted
        ? HIGHLIGHT_BORDER
        : uncertain
          ? UNCERTAIN_BORDER
          : BORDER,
      highlight: { background, border: HIGHLIGHT_BORDER },
      hover: { background, border: HIGHLIGHT_BORDER },
    },
    shapeProperties: { borderDashes: uncertain ? [4, 3] : false },
    font: {
      color: highlighted ? HIGHLIGHT_BORDER : LABEL,
      size: highlighted ? 12 : 9,
    },
    title: nodeTitle(n),
  };
}

function toEdge(e: ProjectionEdge): Edge {
  // Uncertain edges must not read as fact (spec §36.2), so resolution drives
  // line style, not just colour.
  const uncertain = e.resolution === "probable" || e.confidence < 0.8;
  const color = edgeColorFor(e.type, uncertain);
  return {
    id: e.id,
    from: e.source,
    to: e.target,
    width: 1.4,
    dashes: uncertain ? [5, 4] : false,
    color: { color, highlight: color, hover: color, opacity: 1 },
    arrows: { to: { enabled: true, scaleFactor: 0.6, type: "triangle" } },
    title: `${e.type} · confidence ${e.confidence.toFixed(2)}`,
  };
}

const OPTIONS: Options = {
  autoResize: true,
  nodes: { labelHighlightBold: false },
  edges: { smooth: { enabled: true, type: "dynamic", roundness: 0.5 } },
  interaction: {
    hover: true,
    tooltipDelay: 200,
    hideEdgesOnDrag: false,
    // zoomSpeed is deliberately left at its default: overriding it makes zoom
    // behave inconsistently across mice.
  },
  physics: {
    solver: "forceAtlas2Based",
    forceAtlas2Based: {
      gravitationalConstant: -70,
      centralGravity: 0.008,
      springLength: 90,
      springConstant: 0.09,
      avoidOverlap: 0.4,
    },
    stabilization: { enabled: true, iterations: 400, fit: true },
  },
};

export function GraphView({ projection, highlighted = [], onSelect }: Props) {
  const containerRef = useRef<HTMLDivElement>(null);
  const networkRef = useRef<Network | null>(null);
  const nodesRef = useRef<DataSet<Node> | null>(null);
  const edgesRef = useRef<DataSet<Edge> | null>(null);
  const [expanding, setExpanding] = useState<string | null>(null);

  useEffect(() => {
    if (!containerRef.current) return;

    const nodes = new DataSet<Node>(
      projection.nodes.map((n) => toNode(n, highlighted.includes(n.id))),
    );
    const edges = new DataSet<Edge>(projection.edges.map(toEdge));

    const network = new Network(
      containerRef.current,
      { nodes, edges },
      OPTIONS,
    );

    networkRef.current = network;
    nodesRef.current = nodes;
    edgesRef.current = edges;

    // Physics only runs to lay the graph out. Freezing it afterwards keeps the
    // view stable while panning, dragging or expanding.
    network.on("stabilizationIterationsDone", () => {
      network.setOptions({ physics: { enabled: false } });
    });

    network.on("click", (params: { nodes: string[] }) => {
      const id = params.nodes[0];
      if (!id) return;
      const node = nodes.get(id);
      if (node) onSelect?.(id, String(node.label ?? id));
    });

    // Progressive expansion (spec §24.3): double-click pulls in neighbours
    // rather than rendering the whole graph up front.
    network.on("doubleClick", async (params: { nodes: string[] }) => {
      const id = params.nodes[0];
      if (!id) return;
      setExpanding(id);
      try {
        const sub = await api.neighbors(id, 1, 40);
        const newNodes = sub.nodes
          .filter((n) => !nodes.get(n.id))
          .map((n) => toNode(n, highlighted.includes(n.id)));
        nodes.add(newNodes);

        const newEdges = sub.edges
          .filter(
            (e) =>
              !edges.get(e.id) &&
              Boolean(nodes.get(e.source)) &&
              Boolean(nodes.get(e.target)),
          )
          .map(toEdge);
        edges.add(newEdges);

        if (newNodes.length > 0 || newEdges.length > 0) {
          // Re-run physics for the additions only; the handler above freezes it
          // again once the layout settles.
          network.setOptions({
            physics: { enabled: true, stabilization: { fit: false } },
          });
          network.stabilize();
        }
      } catch {
        // Expansion is best-effort; the existing view stays usable.
      } finally {
        setExpanding(null);
      }
    });

    return () => {
      network.destroy();
      networkRef.current = null;
      nodesRef.current = null;
      edgesRef.current = null;
    };
    // `highlighted` is deliberately NOT a dependency. Including it rebuilt the
    // entire graph — full teardown, re-layout, lost pan and zoom — every time
    // a citation was clicked. Highlighting is applied as a data update in the
    // effect below instead.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [projection, onSelect]);

  // Apply highlighting and re-focus in place, so clicking a citation moves the
  // graph to the cited entity without discarding the user's current view
  // (spec §23.6).
  useEffect(() => {
    const network = networkRef.current;
    const nodes = nodesRef.current;
    if (!network || !nodes) return;

    const updates: Node[] = [];
    nodes.forEach((node) => {
      const id = String(node.id);
      const on = highlighted.includes(id);
      const wasOn = node.borderWidth === 4;
      if (on === wasOn) return;
      updates.push({
        id,
        borderWidth: on ? 4 : 2,
        borderWidthSelected: on ? 4 : 3,
        color: {
          ...(typeof node.color === "object" ? node.color : {}),
          border: on
            ? HIGHLIGHT_BORDER
            : node.shapeProperties?.borderDashes
              ? UNCERTAIN_BORDER
              : BORDER,
        },
        font: {
          color: on ? HIGHLIGHT_BORDER : LABEL,
          size: on ? 12 : 9,
        },
      });
    });
    if (updates.length > 0) nodes.update(updates);

    if (highlighted.length === 0) return;
    const targets = highlighted.filter((id) => nodes.get(id));
    if (targets.length > 0) {
      network.fit({
        // A single cited entity has a zero-size bounding box, so without a cap
        // the fit would zoom in until it is the only thing on screen.
        nodes: targets,
        maxZoomLevel: 1,
        animation: { duration: 300, easingFunction: "easeInOutQuad" },
      });
    }
  }, [highlighted]);

  return (
    <div className="graph-wrap">
      <div ref={containerRef} className="graph-canvas" />
      <div className="graph-hint">
        click to inspect · double-click to expand
        {projection.truncated && " · view truncated"}
        {expanding && " · expanding…"}
      </div>
    </div>
  );
}
