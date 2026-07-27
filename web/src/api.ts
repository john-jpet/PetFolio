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

  /** The whole structural graph. `limit` is a rendering cap, not a page size. */
  repositoryView: (id: string, limit = 1500) =>
    get<Projection>(`/api/v1/views/repository/${id}?limit=${limit}`),

  neighbors: (entityId: string, depth = 1, limit = 60) =>
    get<Projection>(
      `/api/v1/entities/${encodeURIComponent(entityId)}/neighbors?depth=${depth}&limit=${limit}`,
    ),

  chat: (question: string, repositoryId?: string) =>
    post<ChatResponse>("/api/v1/chat", {
      question,
      repository_id: repositoryId,
    }),

  sync: (id: string) =>
    post<unknown>(`/api/v1/repositories/${id}/sync`, { wait: false }),
};
