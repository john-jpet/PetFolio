# PetFolio

**A living knowledge graph of your engineering portfolio.**

PetFolio turns GitHub repositories into a queryable graph of engineering
entities — files, packages, symbols, call edges, documentation, commits — and
answers questions about them with citations that point at real source lines at
a specific commit.

The distinguishing property is the order of operations: **deterministic
retrieval runs first, and the language model only ever synthesizes evidence
that retrieval already selected.** The model has no repository access, no
tools, and every citation it produces is validated against the supplied
evidence before the answer is returned. When retrieval finds nothing relevant,
the system says so rather than answering from general knowledge.

This repository implements a **vertical slice** of [`tech_spec.md`](tech_spec.md):
one thin path through every architectural layer, proven end to end against a
real repository, rather than a subset of layers built to completion.

---

## Status

Working today, verified against [`john-jpet/PetDB`](https://github.com/john-jpet/PetDB):

| | |
|---|---|
| Graph | 40 files, 13 directories, 377 symbols, 190 resolved call edges, 9 IMPLEMENTS |
| Documentation | 1 document, 5 sections, 5 chunks, 10 package links |
| Search | 383 documents, all embedded with a local MiniLM model |
| Full index | ~13s cold, ~3.5s warm |
| Tests | 106 test functions across 10 packages |

`scripts/acceptance.sh` asserts 16 end-to-end properties including that every
cited line range genuinely exists at the indexed commit.

**Not yet built:** concept and decision extraction (spec §18, §15.3), the
evolution and concept views (§23.4, §23.5), multi-repository projects (§13.3),
languages beyond Go and Markdown, and reconciliation scheduling (§9.7). See
[Deviations from the spec](#deviations-from-the-spec) for design decisions that
differ from the written spec, and why.

---

## Architecture

```
GitHub ──webhook──> /webhooks/github ──> debounce ──> repository lock (fencing)
                                                            │
                                                            ▼
                          bare mirror ──> diff ──> parse (tree-sitter)
                                                            │
                                                            ▼
                                           identity resolution (stable IDs)
                                                            │
                                    ┌───────────────────────┴──────────┐
                                    ▼                                  ▼
                              Neo4j (graph)                 Postgres (search + state)
                                    │                                  │
                                    └───────────────┬──────────────────┘
                                                    ▼
                                     retrieval: traversal + hybrid search
                                                    ▼
                                       evidence bundle (ranked, budgeted)
                                                    ▼
                                    LLM gateway (mock by default) + citation validation
                                                    ▼
                                          React + Cytoscape frontend
```

**Two stores, deliberately.** Neo4j is the structural source of truth for
engineering entities and relationships. Postgres owns operational state — the
repository registry, sync jobs, webhook deliveries — plus search documents and
their embeddings. Neither duplicates the other's job.

### Packages

| Package | Responsibility |
|---|---|
| `internal/config` | Configuration; redacts secrets via `slog.LogValuer` |
| `internal/store` | Postgres pool, Neo4j driver, migrations, graph schema |
| `internal/github` | GitHub REST client; classifies permanent vs retryable errors |
| `internal/gitmirror` | Bare mirrors, diffs with rename detection, blob reads |
| `internal/parser` | Tree-sitter Go adapter and Markdown parser → normalized IR |
| `internal/identity` | Stable IDs and the descending-confidence matching ladder |
| `internal/graph` | Idempotent Neo4j mutations, reads, and view projections |
| `internal/indexer` | Full and incremental ingestion pipelines |
| `internal/embed` | Local embeddings: MiniLM via ONNX, lexical fallback |
| `internal/search` | Search-document index and hybrid vector + full-text query |
| `internal/retrieval` | Intent classification, traversal templates, evidence assembly |
| `internal/llm` | Provider abstraction, prompt building, citation validation, redaction |
| `internal/sync` | Repository locks with fencing, webhook intake, smee forwarding |
| `internal/registry` | Repository registry and checkpoint state |
| `internal/api` | HTTP surface |

---

## Getting started

### Prerequisites

- **Go 1.26+** with **cgo enabled** — tree-sitter is a C library
- A C compiler (MSYS2/mingw on Windows, gcc or clang elsewhere)
- **Docker** for Neo4j and Postgres
- **Node 20+** for the frontend
- A GitHub **fine-grained personal access token** with `Contents: Read`

### 1. Configure

```bash
cp .env.example .env
```

Set at minimum `GITHUB_TOKEN`. Leave `LLM_MODE` unset — it defaults to `mock`,
which makes no API calls at all.

### 2. Start the datastores

```bash
make up
```

Brings up Neo4j 5.26 Community and Postgres 17 with pgvector, on persistent
volumes. Schema is applied automatically on first server start.

### 3. Download the embedding model (optional but recommended)

```bash
mkdir -p models/all-MiniLM-L6-v2 models/onnxruntime

curl -L -o models/all-MiniLM-L6-v2/model.onnx \
  https://huggingface.co/sentence-transformers/all-MiniLM-L6-v2/resolve/main/onnx/model.onnx
curl -L -o models/all-MiniLM-L6-v2/vocab.txt \
  https://huggingface.co/sentence-transformers/all-MiniLM-L6-v2/resolve/main/vocab.txt

# The runtime version must match what the Go binding expects — see the warning below.
curl -L -o /tmp/ort.zip \
  https://github.com/microsoft/onnxruntime/releases/download/v1.26.0/onnxruntime-win-x64-1.26.0.zip
unzip -q /tmp/ort.zip -d models/onnxruntime
cp models/onnxruntime/onnxruntime-win-x64-1.26.0/lib/onnxruntime.dll models/onnxruntime/
```

About 500 MB on disk, all gitignored. Without these files the server still
starts and falls back to a lexical embedder, with noticeably weaker semantic
recall — it will log a warning saying so.

> **The onnxruntime version is load-bearing.** `onnxruntime_go` v1.31 requests
> ORT **API version 26**; onnxruntime 1.20.1 supports only up to 20 and fails
> at init with `Error setting ORT API base: 2`. There is no compile-time
> signal. If embeddings break after a dependency bump, check the binding's
> expected runtime version before anything else.

### 4. Run

```bash
make run                     # API on :8080
cd web && npm install && npm run dev   # UI on :5173
```

### 5. Index a repository

```bash
curl -X POST localhost:8080/api/v1/repositories \
  -H 'Content-Type: application/json' \
  -d '{"full_name":"john-jpet/PetDB"}'

# Poll until status is sync_queued, then:
curl -X POST localhost:8080/api/v1/repositories/$ID/sync \
  -H 'Content-Type: application/json' -d '{"wait":true}'
```

Open http://localhost:5173 and ask *"How does PetDB recover after crashes?"*

---

## Live synchronization

A local machine has no public URL, so GitHub cannot deliver webhooks directly.
[smee.io](https://smee.io) bridges the gap: create a channel, set `SMEE_URL`,
and the server subscribes and replays deliveries locally **with the signature
header intact** — so HMAC validation is genuinely exercised in development
rather than bypassed.

1. Create a channel at https://smee.io/new
2. Set `SMEE_URL` and `GITHUB_WEBHOOK_SECRET` in `.env`
3. Add a webhook on the repository: your smee URL, content type
   `application/json`, the same secret, **Just the push event**

Deliveries are validated, deduplicated on delivery ID, debounced to the newest
target commit, and processed under a repository lock.

---

## API

| Method | Path | Purpose |
|---|---|---|
| `GET` | `/healthz`, `/readyz` | Liveness; readiness with per-store detail |
| `POST` | `/api/v1/repositories` | Register a repository, start the mirror clone |
| `GET` | `/api/v1/repositories` | List registered repositories |
| `GET` | `/api/v1/repositories/:id` | Registry entry |
| `DELETE` | `/api/v1/repositories/:id` | Deregister: removes the subgraph, the rows and the mirror |
| `GET` | `/api/v1/repositories/:id/sync-status` | Checkpoint, drift, parser versions, errors |
| `POST` | `/api/v1/repositories/:id/sync` | Index at the target commit (`{"wait":true}` to block) |
| `GET` | `/api/v1/repositories/:id/graph-stats` | Node and edge counts by type |
| `GET` | `/api/v1/repositories/:id/search?q=` | Hybrid vector + full-text search |
| `POST` | `/api/v1/repositories/:id/retrieve` | Evidence bundle without LLM synthesis |
| `POST` | `/api/v1/chat` | Grounded answer with validated citations |
| `GET` | `/api/v1/entities/:id` | Entity detail with provenance |
| `GET` | `/api/v1/entities/:id/neighbors` | Bounded expansion over an allowlist |
| `GET` | `/api/v1/views/portfolio/:id` | Repository and package projection |
| `GET` | `/api/v1/views/code/:id` | File symbols and internal call edges |
| `GET` | `/api/v1/schema`, `/api/v1/schema/:id` | Every node label and relationship type with counts, layer and description |
| `GET` | `/api/v1/summary` | Per-repository file, symbol, call and language totals |
| `GET` | `/api/v1/topology`, `/api/v1/topology/:id` | The whole scoped subgraph, for rendering |
| `POST` | `/webhooks/github` | Signed push deliveries |

`/topology` takes `?symbols=`, `?docs=` and `?external=` to drop a layer, and
`?max=` to cap nodes. Omitting the `:id` covers the whole portfolio; supplying
it scopes to one repository. Both forms are what the UI scope selector drives.

The API exposes **validated projections, not arbitrary Cypher**. Expansion
depth is clamped, node counts are capped, and relationship types come from an
allowlist.

---

## Cost control

The Anthropic API key is only consulted when you explicitly ask for it.

- `LLM_MODE` defaults to **`mock`**. The mock provider answers deterministically
  from the retrieved evidence, cites it correctly, and reports zero tokens.
  Every layer above it — prompt construction, parsing, citation validation, the
  API, the UI — is fully exercised at zero cost.
- `LLM_MODE=live` additionally requires `ANTHROPIC_API_KEY`, and validation
  fails fast if it is missing.
- `LLM_TOKEN_BUDGET` is a hard breaker on cumulative tokens. Once exhausted the
  gateway refuses further calls rather than continuing to spend.
- Insufficient evidence short-circuits **before** any provider call, so a
  question the graph cannot answer costs nothing.
- Search embeddings run entirely locally and never cost anything.

The server logs its mode on every start.

---

## Security

- **Secrets never reach logs.** `Config` implements `slog.LogValuer` and reports
  credentials as presence booleans. A test logs a config full of fake secrets
  and asserts none appear in the output.
- **The GitHub token never touches disk.** Credentials reach git through
  `GIT_CONFIG_*` environment variables rather than a URL-embedded token, keeping
  them out of both `.git/config` and the process argument list.
- **Secret-bearing paths are never indexed**: `.env`, `.env.*`, `*.pem`, `*.key`,
  and dependency and build directories.
- **Evidence is redacted before egress.** Credential-shaped strings — PATs, API
  keys, private key headers, JWTs, assignment-shaped secrets — are replaced
  before anything is sent to a hosted provider. This catches secrets committed
  into ordinary source, which path exclusion cannot.
- **Webhooks are HMAC-verified** with a constant-time comparison, and a receiver
  with no configured secret refuses all deliveries.

---

## Correctness properties

These are enforced structurally and covered by tests, not left to convention.

**Idempotent ingestion.** Nodes are `MERGE`d on stable IDs. Re-running an
identical sync matched all 377 symbols and created zero new nodes; graph counts
were byte-identical.

**One worker per repository.** A unique partial index on `sync_jobs` means a
second concurrent job fails at insert rather than racing a lock check.

**Fencing tokens.** Locks carry a strictly increasing token from a Postgres
sequence. A worker re-validates immediately before advancing the checkpoint, so
a stalled worker that wakes up late finds its token superseded and refuses to
write.

**Checkpoints advance only after success.** A failed sync leaves
`indexed_commit` untouched so the work is retried rather than assumed done.

**Duplicate webhooks are structurally safe.** `delivery_id` is the primary key,
so a replay collides on insert.

**Uncertainty is preserved, not laundered.** Call edges carry
`exact`/`probable`/`unresolved` with a confidence and resolution method.
`IMPLEMENTS` edges inferred by method-set containment are recorded at *probable*
confidence — Go has no `implements` keyword and tree-sitter has no type
information, so these are honest heuristics. The UI renders uncertain edges
dashed rather than solid.

**Ambiguous renames are never merged.** When several prior symbols are equally
plausible, the resolver creates a new entity and records `POSSIBLY_RENAMED_TO`
edges instead of silently picking one. A wrong merge corrupts history invisibly;
a spurious node is visible and cheap to reconcile.

**Citations are validated and rewritten.** File paths and line ranges come from
the retrieved evidence, never from the model — a plausible-looking but invented
line number cannot reach the user. Unsupported citations are dropped, and the
answer's confidence is reduced when that happens.

---

## Language coverage

| Language | Adapter | Extracted |
|---|---|---|
| Go | tree-sitter | functions, methods, types, constants, calls, implements |
| TypeScript / JS | tree-sitter | functions, classes, interfaces, types, calls |
| Python | tree-sitter | functions, classes, methods, calls |
| C | tree-sitter | functions, structs, enums, typedefs, macros, includes, calls |
| GDScript | hand-written | script and inner classes, methods, signals, exported vars, resources |
| ca65 assembly | hand-written | labels, `.proc` routines, constants, `.export`/`.import`, `jsr`/`jmp` edges |
| Markdown | hand-written | documents, sections, embeddable chunks |

Two of these are deliberately not tree-sitter backed.

**GDScript** has no Go binding for any grammar. Vendoring 1.5 MB of generated C
to parse thirteen files was the worse trade, and its declarations are strictly
line-oriented, so a hand-written adapter loses little. It is *not* aliased to
the Python grammar: `extends Node2D`, `var x := 1`, `signal hit`, `@export` and
`$NodePath` are all syntax errors in Python, so that route would emit ERROR
nodes and invented symbols — worse than none, because the graph would then
assert things that are not true.

**ca65 assembly** was measured before being rejected. The available tree-sitter
assembly grammar targets GAS/x86; run against real 6502 source it recovered 10
of 43 labels in one file, 83 of 129 in a second and all 83 in a third. Recall
that swings between 23% and 100% depending on how many assembler directives a
file uses is worse than none — the graph would look complete while omitting most
of a file. The hand-written rule (an identifier at line start followed by a
colon) *is* the definition of a ca65 label, and matches ground truth exactly on
all three files.

Recognition is deliberately wider than parsing. C++ and Kotlin are detected so
that language statistics and exclusion rules are right, but have no adapter yet;
`PetNES` is 19 C++ files that are counted and skipped.

---

## The interface

A fixed sidebar carries the three views and the repository list; the header it
replaced was taking vertical space the graph wanted. Repositories are listed
with their symbol counts, largest first, so picking one is a single click and
the list doubles as a sense of where the weight sits.

The palette is greyscale with one indigo-violet accent, spent only on the active
rail, focus rings and bar fills. Identifiers and counts are set in a monospaced
face with tabular figures throughout — this is an app about code symbols, so
they align into columns wherever they appear. Light and dark are both first
class, toggled from the sidebar and remembered; the graph canvas gets its own
pair of palettes, since a canvas has no CSS cascade and a fill that carries a
shape on white does not carry it on near-black.

**Ask** puts a question to one repository's graph and answers it from retrieved
evidence, with citations that resolve to a file and line range at the indexed
commit. Clicking a citation switches to the Graph tab and focuses that entity,
because the link would otherwise appear to do nothing. Retrieval is scoped to
one repository end to end — search, traversal and citation validation all key on
it — so the portfolio-wide scope says so rather than silently picking one.

**Graph** renders one repository's subgraph with [vis-network][vis]. The
portfolio-wide view was removed: drawing ten repositories at once resolved into
clusters but nothing in it could be read, and per-repository totals are what the
Dashboard is for. Physics
runs to lay the graph out and is then frozen, so panning and zooming do not
disturb a settled layout. Dragging a node wakes it again — neighbours follow the
node under the cursor, and the graph relaxes for a moment after release before
freezing once more. Panning the canvas deliberately does not wake it. Three toggles drop a layer at a time — `symbols`,
`docs`, `external` — which is the practical lever on density. The pane is
mounted on first visit and then kept mounted: unmounting would discard a layout
that takes seconds to settle along with the user's pan and zoom.

Three things make the layout legible rather than a uniform blob:

- **Containment edges are drawn.** `CONTAINS`, `DEFINES` and `HAS_DOCUMENT`
  carry the repo→directory→file→symbol skeleton — 56% of all edges. An earlier
  renderer nested children inside their parent's box, so drawing the arrows too
  would have doubled every containment relationship; this one has no compound
  nodes, so omitting them expressed containment *nowhere* and left 47–100% of
  nodes as unconnected dots. Including them also made the layout **faster**
  (2,500 nodes settle in ~1.2 s with 3,690 edges, against ~3.5 s with 1,476),
  because a spanning tree gives the solver structure to converge on instead of
  a repulsion-dominated soup.

- **Subtrees are seeded per repository.** forceAtlas2 has no notion of
  disconnected components: it piles them all on the origin, so eleven
  repositories sharing no edge still landed on top of one another. Every node
  starts near its repository's anchor on a grid, and physics refines each
  subtree locally. Unparented external modules are pooled into a single anchor —
  left alone, 400+ single-node "subtrees" each claim a grid cell and fling the
  import edges across a canvas orders of magnitude too wide.

- **Unconnected nodes are dropped**, and the count is reported in the footer. A
  force layout gives an isolated node nothing to settle against, so it drifts to
  the rim and reads as noise. Anything cited is kept regardless.

Stabilization iterations scale down as the graph grows, because a physics step
costs roughly linearly in node count and a fixed count that is instant at 50
nodes takes half a minute at 1000.

**Dashboard** lists every populated node label and relationship type with its
count, grouped by graph layer. What each type means is carried on the row's
tooltip rather than in a third column: as prose it tripled the height of the
table and turned a scannable census into a wall of text.

Two counts that would otherwise mislead are called out explicitly:

- **Nodes vs label assignments.** Summing the per-type counts gives the larger
  number, because every symbol carries two labels (`:Symbol` plus `:Function`,
  `:Struct`, …). A function is one node listed under both. Reporting only the
  sum would silently double-count every symbol.
- **Shared types.** `Module` and `Author` deliberately carry no `repositoryId` —
  an imported module and a commit author are referenced, not owned. Under a
  repository scope they are reached by traversal instead and flagged `shared`,
  because counting them by ownership reports zero for a repository that imports
  dozens.

[vis]: https://visjs.github.io/vis-network/docs/network/

---

## Rate limiting and the read-only question path

Asking a question is the only operation that spends model credit and the only
one an unauthenticated caller can drive in a loop, so it is bounded.

- **Default 10 questions per UTC day with a 10 s cooldown**, keyed on client IP
  and configurable via `CHAT_REQUESTS_PER_DAY` and `CHAT_COOLDOWN_SECONDS`.
  Either may be set to `0` to disable that half.
- **The decision and the increment are one conditional UPSERT.** Checking first
  and writing second lets two concurrent requests both read a count below the
  limit and both proceed — precisely what a limiter exists to stop.
- **Counters live in Postgres**, so a restart does not hand every client a fresh
  allowance and several API processes share one budget.
- **Refusals do not consume quota**, or a client hammering the endpoint could
  never recover. The 429 reports which limit bit and how long to wait; the UI
  counts the cooldown down and re-enables itself.
- It **fails closed** if the limiter itself errors.

`Routes` sets `SetTrustedProxies(nil)`. Gin trusts every proxy by default, which
would let a caller choose their own client IP with one `X-Forwarded-For` header
and make the limit opt-in for anyone who reads the source. Deployments behind a
real proxy must set this to that proxy's address.

Separately, `store.Neo4j` now offers `ReadSession` (`AccessModeRead`) alongside
`Session`, and the graph reader and traverser use it. Neo4j refuses a write
server-side in a read session, including from an auto-commit query that never
goes through `ExecuteRead` — so "asking a question cannot mutate the graph" is
enforced by the database rather than by every caller remembering to.

---

## Deviations from the spec

Where the spec was ambiguous, self-contradictory, or impractical, here is what
was done and why.

**`Symbol` as both a label and an abstraction.** §13.6 lists `Function`,
`Method`, `Struct` as node labels, while §27 declares a uniqueness constraint on
`(n:Symbol)` and §11.5 writes `File DEFINES Symbol`. Resolved with Neo4j
multi-labels: every symbol carries `:Symbol` plus its specific label, so both
readings hold.

**Symbol identity includes the owning file, but survives file moves.** §12.4
lists file identity as an identity component while §12.6 requires identity to
survive a move. Both hold because `SymbolID` produces only a *candidate*: when
the resolver matches an existing symbol on a lower rung of the ladder, it keeps
that symbol's original ID.

**Debouncing makes per-commit symbol attribution lossy.** §9.3 has a worker jump
`A → D`, skipping B and C, while §17.2 derives `Commit INTRODUCES Symbol` by
diffing between indexed revisions. If B and C were never parsed, a symbol's
introduction can only be attributed to the *range*. Attributing it to D would be
wrong. Currently commits are linked to changed files; precise symbol-level
attribution is left for a future pass that parses commit-by-commit when the
range is small.

**Architecture views use real directories, not inferred subsystems.** §34
includes architecture views in the MVP while §35.1 defers architectural
inference to future extensions — the MVP asks for a view of a layer nothing
populates. The architecture view is grounded in actual package structure, which
is real and citable, rather than inferred `Subsystem` nodes.

**Full-text search uses OR-of-lexemes, not AND.** `websearch_to_tsquery` and
`plainto_tsquery` both join terms with AND, so a natural-language question
required every term in one document and matched almost nothing. Ranking does the
work instead.

**Sufficiency is judged on cosine similarity alone.** Neither evidence count nor
composite score works: vector search returns its *k* nearest neighbours
regardless of distance, and traversal bonuses accumulate on whatever was
retrieved. Only cosine similarity has absolute meaning. The threshold (0.35)
sits in the empty band between measured on-topic scores (0.60–0.65) and
off-topic ones (below 0.20), and a test asserts it stays there.

---

## Development

```bash
make check     # fmt, vet, test
make test      # Go tests (cgo required)
make build     # binary to bin/
make down      # stop datastores, keep volumes

cd web && npm run typecheck
bash scripts/acceptance.sh     # end-to-end assertions against a running server
```

Tests requiring model artifacts or a cloned mirror skip cleanly when those are
absent, so a fresh checkout passes.

---

## Licence

Not yet specified.
