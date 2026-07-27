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

/**
 * Stabilization iterations to spend on a graph of `n` nodes.
 *
 * A physics step costs roughly linearly in node count, so a fixed iteration
 * count that feels instant on a 50-node view takes half a minute on a
 * 1000-node one. Measured on the reference machine: ~15 ms/iteration at 200
 * nodes, ~75 ms at 1000. Trading iterations for size keeps the wait at a few
 * seconds across the whole range, at the cost of a looser layout on big
 * graphs — which are a hairball at any iteration count.
 */
function stabilizationIterations(n: number): number {
  return Math.min(400, Math.max(80, Math.round(100000 / Math.max(n, 1))));
}

function optionsFor(nodeCount: number): Options {
  const large = nodeCount > 400;
  // Repulsion has to grow with the graph or the whole thing collapses into one
  // ball: the containment tree alone pulls every symbol toward its file, and at
  // a few hundred nodes the default spacing leaves no room between clusters.
  const spread = Math.min(2.5, Math.max(1, nodeCount / 250));
  return {
    autoResize: true,
    nodes: { labelHighlightBold: false },
    edges: {
      // Dynamic smoothing allocates a support node per edge, which is what
      // makes a few thousand edges crawl. Straight lines above the threshold.
      smooth: large ? false : { enabled: true, type: "dynamic", roundness: 0.5 },
    },
    interaction: {
      hover: true,
      tooltipDelay: 200,
      hideEdgesOnDrag: large,
      // zoomSpeed is deliberately left at its default: overriding it makes zoom
      // behave inconsistently across mice.
    },
    physics: {
      solver: "forceAtlas2Based",
      forceAtlas2Based: {
        gravitationalConstant: -70 * spread,
        centralGravity: 0.008 / spread,
        springLength: 90 * spread,
        springConstant: 0.09,
        avoidOverlap: Math.min(0.9, 0.4 * spread),
      },
      stabilization: {
        enabled: true,
        iterations: stabilizationIterations(nodeCount),
        fit: true,
      },
    },
  };
}

/**
 * Convert a projection into DataSet payloads, tolerating repeats.
 *
 * vis-data throws on a duplicate id, which takes down the whole pane, and an
 * edge naming an absent endpoint makes vis-network invent a blank node. Both
 * are cheap to defend against here, and the API has more than one projection
 * builder capable of emitting the same edge id twice.
 */
function buildData(projection: Projection, highlighted: string[]) {
  const nodes = new Map<string, Node>();
  for (const n of projection.nodes) {
    if (!nodes.has(n.id)) nodes.set(n.id, toNode(n, highlighted.includes(n.id)));
  }
  const edges = new Map<string, Edge>();
  for (const e of projection.edges) {
    if (edges.has(e.id) || !nodes.has(e.source) || !nodes.has(e.target)) continue;
    edges.set(e.id, toEdge(e));
  }
  return { nodes: [...nodes.values()], edges: [...edges.values()] };
}

export function GraphView({ projection, highlighted = [], onSelect }: Props) {
  const containerRef = useRef<HTMLDivElement>(null);
  const networkRef = useRef<Network | null>(null);
  const nodesRef = useRef<DataSet<Node> | null>(null);
  const edgesRef = useRef<DataSet<Edge> | null>(null);
  const [expanding, setExpanding] = useState<string | null>(null);

  useEffect(() => {
    if (!containerRef.current) return;

    const initial = buildData(projection, highlighted);
    const nodes = new DataSet<Node>(initial.nodes);
    const edges = new DataSet<Edge>(initial.edges);

    const network = new Network(
      containerRef.current,
      { nodes, edges },
      optionsFor(projection.nodes.length),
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
        // Same duplicate guard as the initial build: a subgraph can repeat an
        // id both against what is already rendered and within itself.
        const newNodes: Node[] = [];
        const seenNodes = new Set<string>();
        for (const n of sub.nodes) {
          if (nodes.get(n.id) || seenNodes.has(n.id)) continue;
          seenNodes.add(n.id);
          newNodes.push(toNode(n, highlighted.includes(n.id)));
        }
        nodes.add(newNodes);

        const newEdges: Edge[] = [];
        const seenEdges = new Set<string>();
        for (const e of sub.edges) {
          if (edges.get(e.id) || seenEdges.has(e.id)) continue;
          if (!nodes.get(e.source) || !nodes.get(e.target)) continue;
          seenEdges.add(e.id);
          newEdges.push(toEdge(e));
        }
        edges.add(newEdges);

        if (newNodes.length > 0 || newEdges.length > 0) {
          // Re-run physics for the additions only; the handler above freezes it
          // again once the layout settles.
          network.setOptions({
            physics: {
              enabled: true,
              stabilization: {
                enabled: true,
                iterations: stabilizationIterations(nodes.length),
                fit: false,
              },
            },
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
        {projection.nodes.length} nodes · {projection.edges.length} edges ·
        click to inspect · double-click to expand
        {projection.truncated && " · view truncated"}
        {expanding && " · expanding…"}
      </div>
    </div>
  );
}
