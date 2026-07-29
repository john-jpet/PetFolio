import { useEffect, useRef, useState } from "react";
import { DataSet } from "vis-data";
import { Network, type Edge, type Node, type Options } from "vis-network";
import { api, type Projection, type ProjectionEdge, type ProjectionNode } from "../api";

interface Props {
  projection: Projection;
  /** Entity IDs to emphasize, e.g. the ones an answer cited. */
  highlighted?: string[];
  onSelect?: (entityId: string, label: string) => void;
  /** Node and edge colours are chosen per theme; canvas has no CSS cascade. */
  theme?: "light" | "dark";
}

/**
 * Canvas gets no cascade, so every colour vis-network draws has to be handed to
 * it explicitly — and swapped when the theme does.
 *
 * The two palettes are not inversions of one another. On a light canvas a fill
 * carries a shape at low lightness and high chroma; on a dark one the same hue
 * has to be lifted well past its light-mode lightness or the node reads as a
 * hole rather than an object.
 */
interface Palette {
  border: string;
  uncertain: string;
  highlight: string;
  label: string;
  labelStroke: string;
  edge: string;
  edgeFaint: string;
  types: Record<string, string>;
}

const TYPE_HUES_LIGHT: Record<string, string> = {
  repository: "#475569",
  package: "#1d6fd0",
  directory: "#1d6fd0",
  file: "#0f766e",
  interface: "#7c3aed",
  struct: "#b45309",
  class: "#b45309",
  method: "#be123c",
  function: "#15803d",
  module: "#6d28d9",
  document: "#a16207",
  document_section: "#a16207",
  documentation_chunk: "#ca8a04",
  constant: "#64748b",
  variable: "#64748b",
  type_alias: "#0e7490",
  enum: "#a21caf",
};

const TYPE_HUES_DARK: Record<string, string> = {
  repository: "#94a3b8",
  package: "#60a5fa",
  directory: "#60a5fa",
  file: "#2dd4bf",
  interface: "#c4b5fd",
  struct: "#fbbf24",
  class: "#fbbf24",
  method: "#fb7185",
  function: "#4ade80",
  module: "#a78bfa",
  document: "#fcd34d",
  document_section: "#fcd34d",
  documentation_chunk: "#fde68a",
  constant: "#94a3b8",
  variable: "#94a3b8",
  type_alias: "#22d3ee",
  enum: "#e879f9",
};

const PALETTES: Record<"light" | "dark", Palette> = {
  light: {
    border: "#ffffff",
    uncertain: "#b45309",
    highlight: "#5b4fd6",
    label: "#1f2328",
    labelStroke: "#ffffff",
    // Measured against the light canvas (#fafbfc): the previous pair sat at
    // about 1.1:1, which drew the containment skeleton as nothing at all.
    edge: "#98a0ab",
    edgeFaint: "#c4cad3",
    types: TYPE_HUES_LIGHT,
  },
  dark: {
    border: "#0e1014",
    uncertain: "#fbbf24",
    highlight: "#8f86f2",
    label: "#e6e8ec",
    labelStroke: "#0e1014",
    edge: "#4b525e",
    edgeFaint: "#2e333c",
    types: TYPE_HUES_DARK,
  },
};
/** How long physics keeps running after a drag is released. */
const SETTLE_MS = 1200;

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
    // The topology layer carries types beyond the code graph. Without these
    // they all collapse onto the default dot and become indistinguishable.
    case "module":
      return "square";
    case "document":
      return "star";
    case "document_section":
      return "diamond";
    case "documentation_chunk":
      return "dot";
    case "constant":
    case "variable":
      return "square";
    case "type_alias":
      return "diamond";
    case "enum":
      return "hexagon";
    default:
      return "dot";
  }
}

function colorFor(type: string, p: Palette): string {
  return p.types[type] ?? (p === PALETTES.light ? "#64748b" : "#8c929e");
}

function edgeColorFor(type: string, uncertain: boolean, p: Palette): string {
  switch (type) {
    case "CALLS":
      return p.types.function;
    case "IMPLEMENTS":
      return p.types.interface;
    // Containment is the skeleton: present everywhere, so it stays quiet and
    // lets the edges that carry meaning read on top of it.
    case "CONTAINS":
    case "DEFINES":
    case "HAS_DOCUMENT":
      return p.edgeFaint;
    // IMPORTS dominates by count; dimming it stops the dependency mesh from
    // burying everything else.
    case "IMPORTS":
      return p.edgeFaint;
    case "DOCUMENTS":
    case "DOCUMENTED_BY":
    case "DESCRIBES_PACKAGE":
    case "REFERENCES_FILE":
      return p.types.document;
    default:
      return uncertain ? p.uncertain : p.edge;
  }
}

function nodeTitle(n: ProjectionNode): string {
  const parts = [`${n.label} · ${n.type}`];
  if (n.path) parts.push(n.path);
  if (n.language) parts.push(n.language);
  parts.push(`confidence ${n.confidence.toFixed(2)}`);
  if (n.inferred) parts.push("inferred");
  if (n.stale) parts.push("stale");
  return parts.join("\n");
}

function toNode(n: ProjectionNode, highlighted: boolean, p: Palette): Node {
  // Low confidence gets a dashed border in addition to a shape cue, so the
  // signal survives for colour-blind viewers (spec §24.4).
  const uncertain = n.confidence < 0.8;
  const background = colorFor(n.type, p);
  return {
    id: n.id,
    label: n.label,
    shape: shapeFor(n.type),
    size: 12 + Math.min(14, (n.size ?? 0) / 3),
    // The border exists to separate overlapping nodes, so it is drawn in the
    // canvas colour. At fit-to-screen zoom a 2px ring on a 12px node is most of
    // the node, which erased the type colour entirely — 1px separates without
    // swallowing the fill.
    borderWidth: highlighted ? 3 : 1,
    borderWidthSelected: highlighted ? 3 : 2,
    color: {
      background,
      border: highlighted ? p.highlight : uncertain ? p.uncertain : p.border,
      highlight: { background, border: p.highlight },
      hover: { background, border: p.highlight },
    },
    shapeProperties: { borderDashes: uncertain ? [4, 3] : false },
    font: {
      color: highlighted ? p.highlight : p.label,
      size: highlighted ? 12 : 9,
      // A halo keeps a label legible where it crosses an edge or a neighbour.
      strokeWidth: 3,
      strokeColor: p.labelStroke,
    },
    title: nodeTitle(n),
  };
}

function toEdge(e: ProjectionEdge, p: Palette): Edge {
  // Uncertain edges must not read as fact (spec §36.2), so resolution drives
  // line style, not just colour.
  const uncertain = e.resolution === "probable" || e.confidence < 0.8;
  const color = edgeColorFor(e.type, uncertain, p);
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
        // Baseline tuned for a sparse, mostly-tree graph: mild repulsion, a
        // very weak pull to the centre so nothing drifts offscreen, and a long
        // resting edge so containment chains stretch out instead of balling up.
        // Only the repulsion scales with size — raising central gravity to
        // match would fight the spread it is meant to create.
        gravitationalConstant: -50 * spread,
        centralGravity: 0.005,
        springLength: 150,
        springConstant: 0.08,
        avoidOverlap: 0.2,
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
 * Seeds each top-level subtree at its own anchor on a grid.
 *
 * forceAtlas2 has no notion of disconnected components: it piles them all onto
 * the origin, so eleven repositories that share no edge still land on top of
 * one another. Central gravity cannot be turned off to fix that — without it
 * components drift apart without bound.
 *
 * Giving every node a starting position near its repository's anchor separates
 * the components up front and leaves physics to do what it is good at, which is
 * arranging each subtree locally. `parent` already describes the hierarchy, so
 * the root is found by walking up it.
 */
function seedPositions(
  nodes: ProjectionNode[],
): Map<string, { x: number; y: number }> {
  const parentOf = new Map<string, string | undefined>();
  for (const n of nodes) parentOf.set(n.id, n.parent);

  const rootOf = new Map<string, string>();
  const rootFor = (id: string): string => {
    const cached = rootOf.get(id);
    if (cached) return cached;
    // Bounded walk: a malformed parent cycle must not hang the render.
    const path: string[] = [];
    let cur = id;
    for (let i = 0; i < 64; i++) {
      path.push(cur);
      const p = parentOf.get(cur);
      if (!p || !parentOf.has(p) || p === cur) break;
      cur = p;
    }
    for (const step of path) rootOf.set(step, cur);
    return cur;
  };

  const groups = new Map<string, string[]>();
  for (const n of nodes) {
    const r = rootFor(n.id);
    groups.set(r, [...(groups.get(r) ?? []), n.id]);
  }

  // External modules have no parent, so each is its own root. Left alone that
  // hands 400+ single-node "subtrees" their own grid cell and flings the import
  // edges across a canvas orders of magnitude too wide. Pool them into one
  // anchor instead — they are one conceptual group, not hundreds.
  const pooled: string[] = [];
  const subtrees: [string, string[]][] = [];
  for (const [root, members] of groups) {
    if (members.length === 1) pooled.push(...members);
    else subtrees.push([root, members]);
  }
  if (pooled.length > 0) subtrees.push(["__pooled__", pooled]);

  // Sorted largest first so the big repositories get stable anchors, and spaced
  // by subtree size so a 1000-node repository is not given the same room as a
  // 30-node one.
  const roots = subtrees.sort((a, b) => b[1].length - a[1].length);
  const cols = Math.max(1, Math.ceil(Math.sqrt(roots.length)));
  // Grid pitch follows the largest subtree, so no two anchors seed into each
  // other and physics starts from genuinely separated components.
  const widest = Math.max(...roots.map(([, m]) => Math.sqrt(m.length) * 55));
  const spacing = 2 * (60 + widest) * 1.25;
  const out = new Map<string, { x: number; y: number }>();

  roots.forEach(([, members], i) => {
    const radius = 60 + Math.sqrt(members.length) * 55;
    const col = i % cols;
    const row = Math.floor(i / cols);
    const ax = (col - (cols - 1) / 2) * spacing;
    const ay = (row - (Math.ceil(roots.length / cols) - 1) / 2) * spacing;
    members.forEach((id, j) => {
      // Golden-angle spiral: spreads members evenly around the anchor without
      // the clumping a random scatter produces.
      const angle = j * 2.399963;
      const r = radius * Math.sqrt((j + 1) / members.length);
      out.set(id, { x: ax + r * Math.cos(angle), y: ay + r * Math.sin(angle) });
    });
  });
  return out;
}

/**
 * Convert a projection into DataSet payloads, tolerating repeats.
 *
 * vis-data throws on a duplicate id, which takes down the whole pane, and an
 * edge naming an absent endpoint makes vis-network invent a blank node. Both
 * are cheap to defend against here, and the API has more than one projection
 * builder capable of emitting the same edge id twice.
 */
function buildData(projection: Projection, highlighted: string[], p: Palette) {
  const seeds = seedPositions(projection.nodes);
  const nodes = new Map<string, Node>();
  for (const n of projection.nodes) {
    if (nodes.has(n.id)) continue;
    const seed = seeds.get(n.id);
    nodes.set(n.id, { ...toNode(n, highlighted.includes(n.id), p), ...seed });
  }
  const edges = new Map<string, Edge>();
  const connected = new Set<string>();
  for (const e of projection.edges) {
    if (edges.has(e.id) || !nodes.has(e.source) || !nodes.has(e.target)) continue;
    edges.set(e.id, toEdge(e, p));
    connected.add(e.source);
    connected.add(e.target);
  }

  // Drop nodes no edge reaches. A force layout gives an unconnected node
  // nothing to settle against, so it drifts to the rim and reads as noise.
  // Anything cited stays regardless — the citation is the reason it is here.
  const kept: Node[] = [];
  let isolated = 0;
  for (const [id, node] of nodes) {
    if (connected.has(id) || highlighted.includes(id)) kept.push(node);
    else isolated++;
  }
  return { nodes: kept, edges: [...edges.values()], isolated };
}

export function GraphView({
  projection,
  highlighted = [],
  onSelect,
  theme = "dark",
}: Props) {
  const palette = PALETTES[theme];
  const containerRef = useRef<HTMLDivElement>(null);
  const networkRef = useRef<Network | null>(null);
  const nodesRef = useRef<DataSet<Node> | null>(null);
  const edgesRef = useRef<DataSet<Edge> | null>(null);
  const [expanding, setExpanding] = useState<string | null>(null);
  const [settling, setSettling] = useState(false);
  const [drawn, setDrawn] = useState({ nodes: 0, edges: 0, isolated: 0 });
  const [dragging, setDragging] = useState(false);
  const settleTimer = useRef<number | null>(null);

  useEffect(() => {
    if (!containerRef.current) return;

    const initial = buildData(projection, highlighted, palette);
    const nodes = new DataSet<Node>(initial.nodes);
    const edges = new DataSet<Edge>(initial.edges);

    setSettling(initial.nodes.length > 0);
    setDrawn({
      nodes: initial.nodes.length,
      edges: initial.edges.length,
      isolated: initial.isolated,
    });

    const network = new Network(
      containerRef.current,
      { nodes, edges },
      optionsFor(projection.nodes.length),
    );

    networkRef.current = network;
    nodesRef.current = nodes;
    edgesRef.current = edges;

    // Physics runs to lay the graph out, then freezes so panning and zooming
    // do not disturb a settled layout.
    network.on("stabilizationIterationsDone", () => {
      network.setOptions({ physics: { enabled: false } });
      setSettling(false);
    });

    // Dragging a node wakes physics back up so its neighbours follow, then puts
    // it back to sleep once the graph has relaxed. Without this a dragged node
    // tears away from its edges and nothing else reacts.
    //
    // `stabilization: false` matters: the blocking stabilization run is for
    // building a layout from scratch, and re-running it here would freeze the
    // UI mid-gesture instead of animating.
    const wake = () => {
      if (settleTimer.current !== null) {
        window.clearTimeout(settleTimer.current);
        settleTimer.current = null;
      }
      network.setOptions({ physics: { enabled: true, stabilization: false } });
    };
    const sleepSoon = () => {
      settleTimer.current = window.setTimeout(() => {
        network.setOptions({ physics: { enabled: false } });
        settleTimer.current = null;
        setDragging(false);
      }, SETTLE_MS);
    };

    // Both events also fire for canvas panning, which must not wake physics —
    // hence the check that a node is actually under the gesture.
    network.on("dragStart", (params: { nodes: string[] }) => {
      if (params.nodes.length === 0) return;
      setDragging(true);
      wake();
    });
    network.on("dragEnd", (params: { nodes: string[] }) => {
      if (params.nodes.length === 0) return;
      sleepSoon();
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
          newNodes.push(toNode(n, highlighted.includes(n.id), palette));
        }
        nodes.add(newNodes);

        const newEdges: Edge[] = [];
        const seenEdges = new Set<string>();
        for (const e of sub.edges) {
          if (edges.get(e.id) || seenEdges.has(e.id)) continue;
          if (!nodes.get(e.source) || !nodes.get(e.target)) continue;
          seenEdges.add(e.id);
          newEdges.push(toEdge(e, palette));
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
      if (settleTimer.current !== null) {
        window.clearTimeout(settleTimer.current);
        settleTimer.current = null;
      }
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

  // Repaint in place when the theme changes. Rebuilding the network would be
  // simpler but would discard the settled layout and the user's pan and zoom
  // for what is only a change of colour.
  useEffect(() => {
    const nodes = nodesRef.current;
    const edges = edgesRef.current;
    if (!nodes || !edges) return;

    nodes.update(
      projection.nodes
        .filter((n) => nodes.get(n.id))
        .map((n) => {
          const { x, y, ...rest } = toNode(
            n,
            highlighted.includes(n.id),
            palette,
          ) as Node & { x?: number; y?: number };
          void x;
          void y;
          return rest;
        }),
    );
    edges.update(
      projection.edges
        .filter((e) => edges.get(e.id))
        .map((e) => toEdge(e, palette)),
    );
    // Only the palette drives this; the graph itself is rebuilt elsewhere.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [theme]);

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
      const wasOn = node.borderWidth === 3;
      if (on === wasOn) return;
      updates.push({
        id,
        borderWidth: on ? 3 : 1,
        borderWidthSelected: on ? 3 : 2,
        color: {
          ...(typeof node.color === "object" ? node.color : {}),
          border: on
            ? palette.highlight
            : node.shapeProperties?.borderDashes
              ? palette.uncertain
              : palette.border,
        },
        font: {
          color: on ? palette.highlight : palette.label,
          size: on ? 12 : 9,
          strokeWidth: 3,
          strokeColor: palette.labelStroke,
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
      <div className="graph-toolbar">
        <button
          onClick={() => networkRef.current?.fit({ animation: false })}
          title="Fit the whole graph on screen"
        >
          fit
        </button>
      </div>
      <div className="graph-hint">
        {drawn.nodes} nodes · {drawn.edges} edges · click to inspect ·
        double-click to expand · drag to reshape
        {drawn.isolated > 0 && ` · ${drawn.isolated} unconnected hidden`}
        {projection.truncated && " · view truncated"}
        {settling && " · settling…"}
        {dragging && " · physics live"}
        {expanding && " · expanding…"}
      </div>
    </div>
  );
}
