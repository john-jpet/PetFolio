import { useEffect, useRef, useState } from "react";
import cytoscape, { type Core, type ElementDefinition } from "cytoscape";
import { api, type Projection } from "../api";

interface Props {
  projection: Projection;
  /** Entity IDs to emphasize, e.g. the ones an answer cited. */
  highlighted?: string[];
  onSelect?: (entityId: string, label: string) => void;
}

/** Node shape encodes entity type. */
function shapeFor(type: string): string {
  switch (type) {
    case "repository":
      return "round-rectangle";
    case "package":
    case "directory":
      return "rectangle";
    case "file":
      return "round-rectangle";
    case "interface":
      return "diamond";
    case "struct":
    case "class":
      return "hexagon";
    case "method":
      return "triangle";
    default:
      return "ellipse";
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

export function GraphView({ projection, highlighted = [], onSelect }: Props) {
  const containerRef = useRef<HTMLDivElement>(null);
  const cyRef = useRef<Core | null>(null);
  const [expanding, setExpanding] = useState<string | null>(null);

  useEffect(() => {
    if (!containerRef.current) return;

    const elements: ElementDefinition[] = [
      ...projection.nodes.map((n) => ({
        data: {
          id: n.id,
          label: n.label,
          type: n.type,
          confidence: n.confidence,
          size: n.size ?? 0,
          highlighted: highlighted.includes(n.id) ? 1 : 0,
        },
      })),
      ...projection.edges.map((e) => ({
        data: {
          id: e.id,
          source: e.source,
          target: e.target,
          type: e.type,
          confidence: e.confidence,
          // Uncertain edges must not read as fact (spec §36.2), so resolution
          // drives line style, not just colour.
          uncertain: e.resolution === "probable" || e.confidence < 0.8 ? 1 : 0,
        },
      })),
    ];

    const cy = cytoscape({
      container: containerRef.current,
      elements,
      style: [
        {
          selector: "node",
          style: {
            label: "data(label)",
            "font-size": "9px",
            "text-valign": "bottom",
            "text-margin-y": 4,
            "text-wrap": "ellipsis",
            "text-max-width": "110px",
            color: "#e2e8f0",
            shape: (n: any) => shapeFor(n.data("type")) as any,
            "background-color": (n: any) => colorFor(n.data("type")) as any,
            width: (n: any) => 18 + Math.min(26, (n.data("size") || 0) / 2),
            height: (n: any) => 18 + Math.min(26, (n.data("size") || 0) / 2),
            "border-width": 2,
            "border-color": "#0f172a",
          },
        },
        {
          // Low confidence gets a dashed border in addition to a shape cue, so
          // the signal survives for colour-blind viewers (spec §24.4).
          selector: "node[confidence < 0.8]",
          style: { "border-style": "dashed", "border-color": "#f59e0b" },
        },
        {
          selector: "node[highlighted = 1]",
          style: {
            "border-width": 4,
            "border-color": "#fbbf24",
            "font-weight": "bold",
            "font-size": "11px",
          },
        },
        {
          selector: "edge",
          style: {
            width: 1.4,
            "line-color": "#475569",
            "target-arrow-color": "#475569",
            "target-arrow-shape": "triangle",
            "arrow-scale": 0.8,
            "curve-style": "bezier",
          },
        },
        {
          selector: "edge[uncertain = 1]",
          style: { "line-style": "dashed", "line-color": "#78716c" },
        },
        {
          selector: "edge[type = 'CALLS']",
          style: { "line-color": "#0ea5e9", "target-arrow-color": "#0ea5e9" },
        },
        {
          selector: "edge[type = 'IMPLEMENTS']",
          style: { "line-color": "#a855f7", "target-arrow-color": "#a855f7" },
        },
      ],
      layout: {
        name: "cose",
        animate: false,
        nodeRepulsion: () => 9000,
        idealEdgeLength: () => 90,
        padding: 24,
      } as any,
      // wheelSensitivity is deliberately left at its default: Cytoscape warns
      // that overriding it makes zoom behave inconsistently across mice.
    });

    cyRef.current = cy;

    cy.on("tap", "node", (evt) => {
      const node = evt.target;
      onSelect?.(node.id(), node.data("label"));
    });

    // Progressive expansion (spec §24.3): double-click pulls in neighbours
    // rather than rendering the whole graph up front.
    cy.on("dbltap", "node", async (evt) => {
      const id = evt.target.id();
      setExpanding(id);
      try {
        const sub = await api.neighbors(id, 1, 40);
        cy.batch(() => {
          for (const n of sub.nodes) {
            if (cy.getElementById(n.id).empty()) {
              cy.add({
                data: {
                  id: n.id,
                  label: n.label,
                  type: n.type,
                  confidence: n.confidence,
                  size: n.size ?? 0,
                  highlighted: 0,
                },
              });
            }
          }
          for (const e of sub.edges) {
            if (
              cy.getElementById(e.id).empty() &&
              !cy.getElementById(e.source).empty() &&
              !cy.getElementById(e.target).empty()
            ) {
              cy.add({
                data: {
                  id: e.id,
                  source: e.source,
                  target: e.target,
                  type: e.type,
                  confidence: e.confidence,
                  uncertain:
                    e.resolution === "probable" || e.confidence < 0.8 ? 1 : 0,
                },
              });
            }
          }
        });
        cy.layout({ name: "cose", animate: false, padding: 24 } as any).run();
      } catch {
        // Expansion is best-effort; the existing view stays usable.
      } finally {
        setExpanding(null);
      }
    });

    return () => {
      cy.destroy();
      cyRef.current = null;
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
    const cy = cyRef.current;
    if (!cy) return;

    cy.batch(() => {
      cy.nodes().forEach((n) => {
        n.data("highlighted", highlighted.includes(n.id()) ? 1 : 0);
      });
    });

    if (highlighted.length === 0) return;
    const targets = cy.nodes().filter((n) => highlighted.includes(n.id()));
    if (targets.length > 0) {
      cy.animate({ fit: { eles: targets, padding: 80 }, duration: 300 });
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
