// Typed client for the PetFolio API. Mirrors the Go response shapes.

export interface Repository {
  id: string;
  owner: string;
  name: string;
  status: string;
  indexed_branch: string;
  indexed_commit: string | null;
  target_commit: string | null;
  last_sync_at: string | null;
  last_error: string | null;
  parser_versions: Record<string, string>;
  graph_schema_version: string;
  rebuild_required: boolean;
}

export interface SyncStatus {
  repository: string;
  repository_id: string;
  status: string;
  indexed_branch: string;
  indexed_commit: string | null;
  target_commit: string | null;
  behind: boolean;
  mirror_present: boolean;
  parser_versions: Record<string, string>;
  last_sync_at: string | null;
  last_webhook_at: string | null;
  last_error: string | null;
  rebuild_required: boolean;
}

export interface GraphStats {
  files: number;
  directories: number;
  symbols: number;
  symbols_by_kind: Record<string, number>;
  calls: number;
  commits: number;
}

export interface ProjectionNode {
  id: string;
  label: string;
  type: string;
  path?: string;
  confidence: number;
  inferred?: boolean;
  stale?: boolean;
  size?: number;
  /** Compound parent: the renderer nests this node inside it. */
  parent?: string;
  language?: string;
}

export interface TypeCount {
  name: string;
  count: number;
  layer: string;
  description: string;
  primary: boolean;
  /** Not owned by this repository — reached by traversal, and counted for
   *  every repository that reaches it. */
  shared?: boolean;
}

/** What the server allows this client on the question path. */
export interface ChatQuota {
  limit?: number;
  remaining?: number;
}

/** Thrown when the server refuses a question because of a rate limit. */
export class RateLimitError extends Error {
  readonly retryAfterSeconds: number;
  readonly reason: string;
  readonly limitPerDay?: number;
  readonly remaining?: number;

  constructor(
    message: string,
    info: {
      retryAfterSeconds: number;
      reason: string;
      limitPerDay?: number;
      remaining?: number;
    },
  ) {
    super(message);
    this.name = "RateLimitError";
    this.retryAfterSeconds = info.retryAfterSeconds;
    this.reason = info.reason;
    this.limitPerDay = info.limitPerDay;
    this.remaining = info.remaining;
  }
}

export interface SchemaSummary {
  scope: string;
  distinct_nodes: number;
  label_assignments: number;
  total_edges: number;
  node_types: TypeCount[];
  edge_types: TypeCount[];
}

export interface RepositorySummary {
  /** Registry UUID, matching `Repository.id`. */
  repository_id: string;
  /** Subgraph identifier, used only inside the graph store. */
  graph_id: string;
  name: string;
  files: number;
  symbols: number;
  calls: number;
  languages: Record<string, number>;
}

export interface ProjectionEdge {
  id: string;
  source: string;
  target: string;
  type: string;
  confidence: number;
  resolution?: string;
}

export interface Projection {
  nodes: ProjectionNode[];
  edges: ProjectionEdge[];
  truncated: boolean;
  root_id?: string;
}

export interface Citation {
  evidence_id: string;
  repository: string;
  file: string;
  start_line: number;
  end_line: number;
  commit: string;
}

export interface Evidence {
  evidence_id: string;
  type: string;
  title: string;
  qualified_name?: string;
  repository: string;
  file?: string;
  start_line?: number;
  end_line?: number;
  commit?: string;
  excerpt: string;
  score: number;
  confidence: number;
  why: string[];
}

export interface GraphPath {
  from: string;
  relation: string;
  to: string;
}

export interface ChatResponse {
  answer: string;
  citations: Citation[];
  retrieved_entities: string[];
  graph_paths: GraphPath[];
  evidence: Evidence[];
  confidence: number;
  limitations: string[];
  intent: string;
  model: string;
  mode: string;
  usage: {
    input_tokens: number;
    output_tokens: number;
    dropped_citations: number;
    budget_remaining: number;
  };
}

/** Narrows an unknown/absent numeric field without turning null into 0. */
function numberOrUndefined(v: unknown): number | undefined {
  if (v === null || v === undefined || v === "") return undefined;
  const n = Number(v);
  return Number.isFinite(n) ? n : undefined;
}

async function get<T>(path: string): Promise<T> {
  const res = await fetch(path);
  if (!res.ok) {
    const body = await res.text();
    throw new Error(`${res.status} ${res.statusText}: ${body.slice(0, 200)}`);
  }
  return res.json() as Promise<T>;
}

async function post<T>(path: string, body: unknown): Promise<T> {
  const res = await fetch(path, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(body),
  });
  if (!res.ok) {
    const text = await res.text();
    throw new Error(`${res.status} ${res.statusText}: ${text.slice(0, 200)}`);
  }
  return res.json() as Promise<T>;
}

export const api = {
  listRepositories: () =>
    get<{ repositories: Repository[]; count: number }>("/api/v1/repositories"),

  syncStatus: (id: string) =>
    get<SyncStatus>(`/api/v1/repositories/${id}/sync-status`),

  graphStats: (id: string) =>
    get<{ repository: string; graph: GraphStats }>(
      `/api/v1/repositories/${id}/graph-stats`,
    ),

  portfolioView: (id: string, limit = 40) =>
    get<Projection>(`/api/v1/views/portfolio/${id}?limit=${limit}`),

  neighbors: (entityId: string, depth = 1, limit = 60) =>
    get<Projection>(
      `/api/v1/entities/${encodeURIComponent(entityId)}/neighbors?depth=${depth}&limit=${limit}`,
    ),

  schema: (repositoryId?: string) =>
    get<SchemaSummary>(
      repositoryId ? `/api/v1/schema/${repositoryId}` : "/api/v1/schema",
    ),

  summary: () =>
    get<{ repositories: RepositorySummary[]; count: number }>("/api/v1/summary"),

  topology: (
    repositoryId?: string,
    layers: { symbols?: boolean; docs?: boolean; external?: boolean } = {},
    max = 4000,
  ) => {
    const base = repositoryId
      ? `/api/v1/topology/${repositoryId}`
      : "/api/v1/topology";
    const q = new URLSearchParams({
      symbols: String(layers.symbols ?? true),
      docs: String(layers.docs ?? true),
      external: String(layers.external ?? true),
      max: String(max),
    });
    return get<Projection>(`${base}?${q}`);
  },

  /**
   * Asks a question. Handled separately from `post` because the rate limit is
   * part of this endpoint's contract: a refusal carries how long to wait, and
   * an accepted request reports what is left of the allowance.
   */
  chat: async (
    question: string,
    repositoryId?: string,
  ): Promise<{ response: ChatResponse; quota: ChatQuota }> => {
    const res = await fetch("/api/v1/chat", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ question, repository_id: repositoryId }),
    });

    if (res.status === 429) {
      const body = await res.json().catch(() => ({}) as Record<string, unknown>);
      throw new RateLimitError(
        typeof body.error === "string" ? body.error : "Rate limit reached.",
        {
          retryAfterSeconds: Number(body.retry_after_seconds) || 1,
          reason: typeof body.reason === "string" ? body.reason : "",
          limitPerDay: numberOrUndefined(body.limit_per_day),
          remaining: numberOrUndefined(body.remaining),
        },
      );
    }
    if (!res.ok) {
      const text = await res.text();
      throw new Error(`${res.status} ${res.statusText}: ${text.slice(0, 200)}`);
    }

    return {
      response: (await res.json()) as ChatResponse,
      quota: {
        limit: numberOrUndefined(res.headers.get("X-RateLimit-Limit")),
        remaining: numberOrUndefined(res.headers.get("X-RateLimit-Remaining")),
      },
    };
  },

  sync: (id: string) =>
    post<unknown>(`/api/v1/repositories/${id}/sync`, { wait: false }),
};
