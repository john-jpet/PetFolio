# Technical Specification: PetFolio

## An Incrementally Synchronized Engineering Knowledge Graph with Graph-Grounded LLM Retrieval

**Version:** 1.0
**Status:** Proposed
**Primary backend language:** Go
**Primary graph database:** Neo4j
**Target platform:** Responsive web application
**Project type:** Static analysis, graph systems, synchronization infrastructure, retrieval, and LLM-assisted exploration

---

## 1. Executive Summary

PetFolio is a continuously synchronized knowledge graph representing a software engineer’s complete body of work.

Instead of indexing repositories as isolated collections of files or embedding entire codebases as unstructured text, PetFolio extracts structured engineering entities such as:

* repositories;
* projects;
* directories;
* files;
* packages;
* modules;
* functions;
* methods;
* classes;
* structs;
* interfaces;
* dependencies;
* commits;
* pull requests;
* issues;
* releases;
* architectural concepts;
* design decisions;
* benchmarks;
* documentation;
* implementation evidence.

These entities are stored in Neo4j and connected through explicit, provenance-backed relationships.

PetFolio incrementally synchronizes with GitHub. When a repository changes, the system identifies affected files, reparses only the required source units, updates derived graph entities, reconnects cross-file relationships, refreshes affected semantic summaries, and advances the repository synchronization checkpoint.

The system also provides graph-grounded question answering. User questions are resolved through:

1. intent detection;
2. entity identification;
3. deterministic graph traversal;
4. semantic retrieval;
5. evidence ranking;
6. context assembly;
7. LLM synthesis;
8. source citation.

The LLM does not independently inspect a repository or invent graph structure. It receives only retrieved graph entities, code excerpts, documentation, provenance, and query metadata.

PetFolio is intended to function as both:

* a personal engineering knowledge system;
* an interactive portfolio that demonstrates how projects, technologies, concepts, and engineering decisions connect across repositories.

---

# 2. Product Vision

## 2.1 Problem

A software engineer’s work is usually fragmented across:

* multiple GitHub repositories;
* source files;
* READMEs;
* technical specifications;
* commit histories;
* pull requests;
* design notes;
* issue trackers;
* project websites;
* benchmark results.

Traditional repository search answers local questions such as:

> Where is this function defined?

Embedding-based code assistants answer similarity questions such as:

> Which snippets appear related to this phrase?

Neither approach naturally answers portfolio-level engineering questions such as:

* Where have I implemented message durability?
* Which projects demonstrate systems programming?
* How did PetDB’s recovery design evolve?
* Which repositories use producer-consumer architectures?
* Where have I implemented idempotency?
* What evidence shows experience with embedded systems?
* How are jMessage and PetDB architecturally connected?
* Why was Go selected over Rust for a particular project?

PetFolio addresses this by maintaining an explicit, queryable model of engineering work across repository boundaries.

## 2.2 Positioning

PetFolio should not be positioned as another “chat with your code” application.

Its primary value is:

> A living, incrementally synchronized graph of engineering knowledge.

The chat interface is one consumer of that graph.

Other consumers include:

* graph exploration;
* architecture views;
* project comparison;
* engineering-history timelines;
* skill-evidence generation;
* recruiter-oriented portfolio summaries;
* cross-repository concept search.

---

# 3. Goals

## 3.1 Knowledge Organization

Transform many repositories into a unified engineering graph.

PetFolio must represent both physical code structure and higher-level engineering meaning.

## 3.2 Explainability

Every answer should be traceable to concrete evidence such as:

* graph nodes;
* graph relationships;
* source files;
* code excerpts;
* documentation sections;
* commits;
* pull requests;
* issues;
* benchmark records.

## 3.3 Incremental Synchronization

Repositories must remain current without requiring complete graph rebuilds after every push.

## 3.4 Interactive Exploration

Users should be able to navigate:

* portfolio-level relationships;
* project architecture;
* module dependencies;
* symbol call graphs;
* engineering history;
* shared concepts across repositories.

## 3.5 Cross-Repository Reasoning

The system should connect engineering evidence across otherwise separate repositories.

## 3.6 Deterministic Retrieval Before Generation

The LLM must synthesize retrieved evidence rather than act as the primary code-retrieval mechanism.

## 3.7 Versioned Extraction

Parser, schema, prompt, and extractor changes must be observable and migratable.

---

# 4. Non-Goals for Version 1

The initial version will not:

* replace a full IDE;
* perform complete compiler-grade semantic analysis for every supported language;
* guarantee perfect cross-language call-graph resolution;
* automatically edit source code;
* execute untrusted repository code;
* index private repositories without explicit authorization;
* ingest an entire organization by default;
* support multiple users;
* ingest Jira in the first release;
* infer every architectural concept automatically;
* treat LLM-generated claims as ground truth;
* maintain a complete temporal graph of every historical repository state;
* replace GitHub as the authoritative source of repository history.

---

# 5. Core User Experiences

## 5.1 Portfolio Exploration

Users can view:

```text
Projects
    ↓
Domains
    ↓
Technologies
    ↓
Concepts
    ↓
Evidence
```

Example:

```text
PetDB
    BUILT_WITH → Go
    IN_DOMAIN → Storage Systems
    IMPLEMENTS → Write-Ahead Logging
    IMPLEMENTS → Bloom Filters
    IMPLEMENTS → LSM Trees
```

## 5.2 Architecture Exploration

Users can traverse:

```text
Project
    ↓
Subsystem
    ↓
Component
    ↓
Module
    ↓
File
    ↓
Symbol
```

## 5.3 Cross-Project Concept Search

Example:

> Show every place I implemented idempotency.

Result:

```text
Idempotency
├── jMessage WebSocket send path
├── Tier 1 client message recovery
├── Upload completion handling
└── PetDB replay safeguards
```

Each result links to source-backed evidence.

## 5.4 Engineering-History Exploration

Example:

> Show the evolution of PetDB’s storage engine.

Result may connect:

```text
Issue
    ↓
Commit
    ↓
Changed File
    ↓
Introduced Symbol
    ↓
Implemented Concept
    ↓
Release
```

## 5.5 Grounded Chat

Example:

> How does PetDB recover after crashes?

PetFolio retrieves:

* the PetDB project;
* recovery subsystem;
* WAL concept;
* replay-related functions;
* relevant source files;
* design documentation;
* commits that introduced or modified recovery;
* provenance.

The LLM receives only this selected evidence.

---

# 6. High-Level Architecture

```text
                              GitHub
                                 │
              ┌──────────────────┴──────────────────┐
              │                                     │
        Webhook Events                      GitHub Reconciliation
              │                                     │
              └──────────────────┬──────────────────┘
                                 │
                      Repository Registry
                                 │
                         Sync Coordinator
                                 │
                  Repository-Scoped Job Queue
                                 │
                         Repository Worker
                                 │
            ┌────────────────────┼────────────────────┐
            │                    │                    │
      Git Metadata         Source Parsing      Documentation Parsing
      Extraction           with Tree-sitter    and Section Extraction
            │                    │                    │
            └────────────────────┼────────────────────┘
                                 │
                      Normalization Pipeline
                                 │
                        Entity Resolution
                                 │
                    Graph Mutation Generation
                                 │
                 Neo4j Transaction Application
                                 │
                     Relationship Resolution
                                 │
                    Semantic Enrichment Queue
                                 │
            ┌────────────────────┴────────────────────┐
            │                                         │
         Neo4j                              PostgreSQL + pgvector
  Structural Knowledge Graph               Text Chunks and Embeddings
            │                                         │
            └────────────────────┬────────────────────┘
                                 │
                         Retrieval Engine
                                 │
                    Evidence Assembly Layer
                                 │
                           LLM Gateway
                                 │
             ┌───────────────────┴───────────────────┐
             │                                       │
      React Graph Explorer                     Chat Interface
```

---

# 7. Technology Stack

## 7.1 Frontend

* React
* TypeScript
* Vite or Next.js
* Cytoscape.js
* TanStack Query
* React Router
* Tailwind CSS or CSS Modules
* React Flow only for curated architecture diagrams

Cytoscape.js should be the primary graph-rendering system because the product centers on arbitrary graph exploration.

React Flow may be used for intentionally arranged subsystem or architecture views, but not as the general-purpose knowledge-graph renderer.

## 7.2 Backend

* Go
* Gin
* official Neo4j Go driver
* pgx for PostgreSQL
* go-github or direct GitHub REST/GraphQL clients
* structured logging with slog or Zap
* OpenTelemetry
* Prometheus-compatible metrics

## 7.3 Graph Database

* Neo4j

## 7.4 Vector and Text Retrieval

Preferred:

* PostgreSQL
* pgvector
* PostgreSQL full-text search

Alternative:

* Qdrant for dedicated vector retrieval

Version 1 should prefer PostgreSQL + pgvector unless a dedicated vector system becomes necessary.

## 7.5 Parsing

* Tree-sitter
* language-specific query files and visitors
* optional Language Server Protocol integration in later versions

## 7.6 Synchronization

* GitHub webhooks
* repository-scoped worker jobs
* Redis, NATS, or PostgreSQL-backed queue
* distributed repository locks
* scheduled reconciliation

## 7.7 Deployment

* Docker
* Docker Compose
* GitHub Actions
* reverse proxy
* persistent Neo4j and PostgreSQL volumes
* object storage only if large generated artifacts are retained

---

# 8. System Components

## 8.1 Repository Registry

The repository registry tracks all indexed repositories and synchronization state.

Each registry entry includes:

* repository ID;
* GitHub installation ID;
* owner;
* repository name;
* default branch;
* indexed branch;
* repository visibility;
* indexed commit;
* target commit;
* last webhook timestamp;
* last successful synchronization;
* last reconciliation;
* synchronization status;
* parser configuration;
* parser version;
* graph schema version;
* semantic extractor version;
* full-rebuild requirement;
* last error;
* retry count.

Example status values:

```text
registered
cloning
initial_index
ready
sync_queued
syncing
enriching
failed
rebuild_required
disabled
deleted
```

## 8.2 GitHub Integration

Responsibilities:

* install through a GitHub App;
* enumerate authorized repositories;
* receive webhook events;
* retrieve commit metadata;
* retrieve branches, tags, releases, pull requests, and issues;
* fetch repository content or use a local clone;
* detect repository deletion or access revocation.

A GitHub App should be preferred over a personal access token for production use.

For local development, a fine-grained personal access token may be used.

## 8.3 Synchronization Coordinator

Responsibilities:

* receive normalized repository change events;
* debounce repeated push events;
* maintain the latest target commit;
* guarantee at most one active mutation job per repository;
* enqueue initial or incremental indexing;
* recover abandoned jobs;
* schedule daily reconciliation;
* schedule parser-driven rebuilds;
* expose synchronization state.

## 8.4 Repository Worker

A repository worker performs one synchronization attempt for one repository.

Responsibilities:

1. acquire repository lock;
2. read current indexed commit;
3. read latest target commit;
4. fetch repository updates;
5. calculate diff;
6. determine affected files;
7. parse changed content;
8. resolve entities;
9. construct graph mutations;
10. apply mutations transactionally;
11. reconnect relationships;
12. enqueue semantic enrichment;
13. advance checkpoint;
14. release lock.

## 8.5 Source Parser

Uses Tree-sitter to extract language-neutral intermediate entities.

Supported languages for Version 1:

* Go;
* C;
* C++;
* TypeScript;
* JavaScript;
* Python;
* Kotlin.

The architecture must support adding language adapters without changing the graph mutation layer.

## 8.6 Git Metadata Parser

Extracts:

* commits;
* branches;
* tags;
* releases;
* authors;
* timestamps;
* changed paths;
* additions and deletions;
* rename detection;
* file history;
* pull requests;
* linked issues where available.

## 8.7 Documentation Parser

Indexes:

* README files;
* Markdown documentation;
* technical specifications;
* architecture decision records;
* design notes;
* benchmark reports;
* release notes.

Documentation is divided into:

* document;
* section;
* paragraph or chunk;
* heading hierarchy;
* code block;
* linked symbol references;
* inferred concepts;
* inferred decisions.

## 8.8 Entity Resolver

The entity resolver converts parser output into stable graph identities.

Responsibilities:

* generate stable entity IDs;
* match existing entities;
* identify renames and moves;
* prevent duplicate nodes;
* resolve cross-file references;
* mark unresolved references;
* maintain aliases;
* preserve historical identity where confidence is sufficient.

## 8.9 Semantic Enrichment Service

Uses deterministic rules and optional LLM extraction to identify higher-level entities such as:

* concepts;
* subsystems;
* architectural components;
* decisions;
* requirements;
* tradeoffs;
* benchmarks;
* skill evidence.

All inferred entities must retain:

* source evidence;
* extractor identity;
* extractor version;
* confidence;
* status;
* review state.

## 8.10 Retrieval Engine

Responsibilities:

* classify query intent;
* identify candidate entities;
* generate graph traversal plans;
* execute parameterized Cypher queries;
* perform semantic retrieval;
* merge structural and semantic results;
* rank evidence;
* enforce context limits;
* return a structured evidence bundle.

## 8.11 LLM Gateway

Responsibilities:

* select configured model;
* construct grounded prompts;
* include only retrieved evidence;
* enforce citation formatting;
* record token usage;
* redact secrets;
* support provider abstraction;
* reject unsupported claims;
* return answer metadata.

## 8.12 Visualization API

Provides graph projections optimized for frontend views rather than exposing unrestricted Cypher directly.

---

# 9. Repository Synchronization Model

## 9.1 Synchronization Sources

PetFolio uses three synchronization paths.

### Real-Time

```text
GitHub Push
    ↓
Webhook
    ↓
Debounce
    ↓
Incremental Sync
```

### Scheduled Reconciliation

```text
Daily Repository Scan
    ↓
Compare Remote Head
    ↓
Detect Missed Changes
    ↓
Incremental Sync
```

### Manual

```text
User Request
    ↓
Incremental Sync or Full Rebuild
```

## 9.2 Repository Locking

Only one graph mutation job may run for a repository at a time.

The lock key should use:

```text
repository:{repository_id}:sync
```

The lock must include:

* owner ID;
* acquisition time;
* expiration time;
* heartbeat;
* fencing token.

The fencing token prevents an expired worker from applying mutations after a newer worker has acquired the lock.

## 9.3 Debouncing

Multiple pushes can arrive while a job is queued or active.

The coordinator should not enqueue one complete job per webhook.

Instead:

1. update `target_commit`;
2. mark the repository dirty;
3. ensure one job exists;
4. allow the active or next worker to synchronize directly to the newest target commit.

Example:

```text
Indexed Commit: A

Webhook 1 → Target B
Webhook 2 → Target C
Webhook 3 → Target D

Worker runs:

A → D
```

Intermediate commits remain represented through Git metadata ingestion even if source parsing jumps directly to the latest tree.

## 9.4 Checkpoint Advancement

The indexed commit must advance only after all required structural graph mutations succeed.

Recommended ordering:

```text
Begin synchronization
    ↓
Parse changed files
    ↓
Write structural graph transaction
    ↓
Resolve cross-file edges
    ↓
Write synchronization audit record
    ↓
Advance indexed commit
    ↓
Commit synchronization state
    ↓
Run optional semantic enrichment
```

Semantic enrichment may be eventually consistent.

Structural correctness must not depend on the LLM stage.

## 9.5 Resumability

A synchronization run records stages:

```text
acquired_lock
fetched_repository
calculated_diff
parsed_files
generated_mutations
applied_graph
resolved_edges
advanced_checkpoint
queued_enrichment
complete
```

Temporary artifacts may be persisted between stages if reparsing is expensive.

## 9.6 Idempotency

Every graph mutation must be safe to retry.

Nodes should use stable IDs.

Example:

```cypher
MERGE (f:File {id: $fileID})
SET
    f.path = $path,
    f.contentHash = $contentHash,
    f.sourceCommit = $sourceCommit
```

Relationships should also use deterministic identity or uniqueness constraints where appropriate.

## 9.7 Reconciliation

Daily reconciliation compares:

* recorded target commit;
* indexed commit;
* current remote head;
* local clone state;
* webhook delivery state.

If the graph is behind, the repository is requeued.

## 9.8 Full Rebuild Triggers

A full repository rebuild may be required when:

* graph schema changes incompatibly;
* parser output format changes;
* identity strategy changes;
* extractor version changes materially;
* repository history is rewritten;
* indexed commit is no longer reachable;
* corruption is detected;
* user requests rebuild.

---

# 10. Incremental Ingestion Pipeline

## 10.1 Pipeline

```text
Repository Job
    ↓
Read Indexed Commit
    ↓
Read Target Commit
    ↓
Fetch Git Objects
    ↓
Calculate Diff
    ↓
Classify Path Changes
    ↓
Determine Parse Set
    ↓
Parse Current Files
    ↓
Resolve Stable Identities
    ↓
Generate Deletions and Upserts
    ↓
Apply Neo4j Transaction
    ↓
Reconnect Cross-File Relationships
    ↓
Update Search Documents
    ↓
Queue Semantic Enrichment
    ↓
Advance Checkpoint
```

## 10.2 Diff Categories

Each changed path is classified as:

```text
added
modified
deleted
renamed
copied
type_changed
```

## 10.3 Affected File Expansion

Only reparsing directly modified files is not always sufficient.

A changed file may affect:

* importers;
* callers;
* implementations;
* interfaces;
* documentation references;
* generated architecture summaries.

The system should distinguish:

### Parse Set

Files whose syntax must be reparsed.

### Resolution Set

Files or nodes whose relationships must be recalculated.

### Enrichment Set

Graph regions whose semantic summaries may need regeneration.

## 10.4 File Replacement Model

For a modified file:

1. identify existing derived entities;
2. parse current content;
3. match stable entities;
4. mark removed entities;
5. update retained entities;
6. insert new entities;
7. rebuild file-owned relationships;
8. reconnect external references;
9. retain historical commit relationships.

The system should not blindly delete all nodes if stable identity can be preserved.

## 10.5 Deleted Files

When a file is deleted:

* mark current file node as deleted or inactive;
* remove current structural containment edges;
* remove unresolved current symbol relationships;
* preserve historical commit relationships;
* preserve historical symbol identity where required for evolution views.

## 10.6 Renamed Files

Use Git rename detection first.

Fallback signals:

* content hash similarity;
* AST similarity;
* matching symbol set;
* directory move patterns.

A file rename should preserve the same logical file identity where confidence exceeds the configured threshold.

---

# 11. Parsing Architecture

## 11.1 Parsing Pipeline

```text
Source File
    ↓
Language Detection
    ↓
Tree-sitter Parser
    ↓
Concrete Syntax Tree
    ↓
Language Adapter
    ↓
Normalized Intermediate Representation
    ↓
Identity Assignment
    ↓
Relationship Extraction
    ↓
Graph Mutation Generation
```

## 11.2 Language Detection

Language should be determined using:

1. repository metadata;
2. file extension;
3. shebang;
4. content heuristics.

Generated files, vendor directories, build outputs, and minified files should be excluded by configurable rules.

## 11.3 Normalized Intermediate Representation

Each language adapter emits a common model.

Example:

```go
type Symbol struct {
    IDCandidate       string
    Kind              SymbolKind
    Name              string
    QualifiedName     string
    Signature         string
    Visibility        string
    StartLine         int
    EndLine           int
    StartByte         int
    EndByte           int
    Documentation     string
    ParentSymbol      string
    Namespace         string
    Language          string
    ContentHash       string
}
```

## 11.4 Extracted Entities

Version 1 extracts:

* directory;
* file;
* package;
* module;
* namespace;
* function;
* method;
* class;
* struct;
* interface;
* enum;
* constant;
* top-level variable;
* import;
* export;
* type alias;
* documentation comment.

Local variables should not be stored by default because they create substantial graph volume with limited portfolio value.

## 11.5 Extracted Relationships

Examples:

```text
Repository CONTAINS Directory
Directory CONTAINS Directory
Directory CONTAINS File
File DECLARES Package
File DEFINES Symbol
Symbol CONTAINS Symbol
Module IMPORTS Module
Symbol REFERENCES Symbol
Function CALLS Function
Struct IMPLEMENTS Interface
Class EXTENDS Class
Method OVERRIDES Method
Symbol DOCUMENTED_BY DocumentationChunk
```

## 11.6 Call Graph Confidence

Static call resolution varies by language.

Each relationship should include:

```text
resolution = exact | probable | unresolved
confidence = 0.0–1.0
resolution_method
```

Example:

```text
exact:
    local function with unambiguous binding

probable:
    method resolved by name and receiver type

unresolved:
    dynamic dispatch or external dependency
```

## 11.7 Parser Versioning

Every parser adapter has a semantic version.

Example:

```text
go-parser: 1.2.0
typescript-parser: 1.0.0
python-parser: 0.8.0
```

Repositories store the latest parser version used per language.

---

# 12. Stable Identity and Entity Resolution

## 12.1 Identity Requirements

Stable identity is necessary for:

* incremental updates;
* rename tracking;
* graph deduplication;
* historical evolution;
* cross-file relationships;
* persistent URLs;
* user annotations.

## 12.2 Repository Identity

Use GitHub’s stable repository ID rather than owner and repository name alone.

```text
repo:{github_repository_id}
```

## 12.3 File Identity

Preferred identity:

```text
file:{repository_id}:{logical_file_id}
```

The logical file ID survives confident renames.

Initial candidates may derive from:

```text
repository_id
path
first_seen_commit
```

## 12.4 Symbol Identity

Primary symbol identity components:

* repository ID;
* language;
* symbol kind;
* qualified name;
* normalized signature;
* namespace or package;
* owning file identity.

Example:

```text
symbol:
repo-123:
go:
method:
petdb.Engine.Recover:
func(*Engine) Recover(context.Context) error
```

## 12.5 Matching Strategy

When reparsing a file, resolve symbols using descending confidence:

1. exact stable ID match;
2. exact qualified name and signature;
3. same container and normalized signature;
4. Git rename or move evidence;
5. AST structural hash;
6. body similarity;
7. documentation similarity;
8. unmatched new entity.

## 12.6 Rename and Move Detection

A symbol may retain identity when:

* its name changes but structure remains highly similar;
* it moves between files;
* its package changes;
* its signature changes slightly.

Identity preservation should only occur above a configured confidence threshold.

Ambiguous cases should create:

```text
POSSIBLY_RENAMED_TO
```

rather than silently merging nodes.

## 12.7 Aliases

Entities may retain aliases:

* old qualified names;
* old file paths;
* previous display names;
* renamed concepts.

Aliases improve historical queries and user search.

---

# 13. Knowledge Graph Model

## 13.1 Graph Layers

PetFolio organizes the graph into six layers.

```text
Portfolio Layer
Project Layer
Architecture Layer
Repository Layer
Symbol Layer
Engineering History Layer
Semantic Evidence Layer
```

---

## 13.2 Portfolio Layer

### Nodes

* Engineer
* Skill
* Domain
* Technology
* Language
* Platform

### Relationships

```text
Engineer OWNS Project
Engineer DEMONSTRATES Skill
Project IN_DOMAIN Domain
Project BUILT_WITH Technology
Project USES_LANGUAGE Language
Project TARGETS Platform
Skill EVIDENCED_BY Evidence
```

---

## 13.3 Project Layer

A project is a product or engineering effort and may span more than one repository.

### Nodes

* Project
* Repository
* Milestone
* Feature
* Release

### Relationships

```text
Project USES Repository
Project HAS_MILESTONE Milestone
Project HAS_FEATURE Feature
Project RELEASED_AS Release
Project DEPENDS_ON Project
Repository PART_OF Project
```

Example:

```text
jMessage
    DEPENDS_ON → PetDB
```

---

## 13.4 Architecture Layer

### Nodes

* Subsystem
* Component
* Service
* Module
* DataStore
* Protocol
* APIEndpoint

### Relationships

```text
Project HAS_SUBSYSTEM Subsystem
Subsystem CONTAINS Component
Component IMPLEMENTED_BY Module
Service EXPOSES APIEndpoint
Component USES DataStore
Component COMMUNICATES_VIA Protocol
Component DEPENDS_ON Component
```

Example:

```text
jMessage
    HAS_SUBSYSTEM → Messaging Reliability

Messaging Reliability
    CONTAINS → Outbox Sync

Outbox Sync
    IMPLEMENTED_BY → web/src/outbox.ts
```

---

## 13.5 Repository Layer

### Nodes

* Repository
* Branch
* Directory
* File
* Package
* Module
* Dependency

### Relationships

```text
Repository HAS_BRANCH Branch
Repository CONTAINS Directory
Directory CONTAINS Directory
Directory CONTAINS File
File BELONGS_TO Package
Package CONTAINS Module
Module IMPORTS Module
Repository DEPENDS_ON Dependency
Repository DEPENDS_ON Repository
Dependency HAS_VERSION DependencyVersion
```

---

## 13.6 Symbol Layer

### Nodes

* Function
* Method
* Class
* Struct
* Interface
* Enum
* Constant
* Variable
* TypeAlias

### Relationships

```text
File DEFINES Symbol
Symbol CONTAINS Symbol
Function CALLS Function
Method CALLS Method
Symbol REFERENCES Symbol
Struct IMPLEMENTS Interface
Class IMPLEMENTS Interface
Class EXTENDS Class
Method OVERRIDES Method
Symbol RETURNS Type
Symbol ACCEPTS Type
Symbol USES Dependency
```

---

## 13.7 Engineering History Layer

### Nodes

* Commit
* PullRequest
* Issue
* Release
* Author
* Benchmark
* Decision
* Requirement

### Relationships

```text
Author AUTHORED Commit
Commit MODIFIES File
Commit INTRODUCES Symbol
Commit REMOVES Symbol
Commit RENAMES Symbol
Commit IMPLEMENTS Decision
PullRequest CONTAINS Commit
PullRequest RESOLVES Issue
Release INCLUDES Commit
Decision ADDRESSES Requirement
Benchmark MEASURES Component
Benchmark PRODUCED_BY Commit
```

---

## 13.8 Semantic Evidence Layer

### Nodes

* Concept
* Pattern
* Tradeoff
* Constraint
* Evidence
* Document
* DocumentSection
* DocumentationChunk

### Relationships

```text
Project IMPLEMENTS Concept
Subsystem IMPLEMENTS Concept
Symbol IMPLEMENTS Concept
Concept RELATED_TO Concept
Decision SELECTS Technology
Decision REJECTS Technology
Decision HAS_TRADEOFF Tradeoff
Decision CONSTRAINED_BY Constraint
Evidence SUPPORTS Concept
Evidence SUPPORTS Skill
Document CONTAINS DocumentSection
DocumentSection CONTAINS DocumentationChunk
DocumentationChunk DESCRIBES Concept
DocumentationChunk DOCUMENTS Symbol
```

---

# 14. Provenance Model

## 14.1 Requirement

Every inferred or extracted entity and relationship must be traceable to its source.

## 14.2 Node Provenance

Each node may include:

* source repository ID;
* source file ID;
* source path;
* source commit;
* start line;
* end line;
* start byte;
* end byte;
* extractor;
* extractor version;
* parser version;
* extraction timestamp;
* confidence;
* current or historical status.

## 14.3 Relationship Provenance

Each relationship may include:

* source entity;
* source file;
* source commit;
* evidence type;
* extractor;
* extractor version;
* confidence;
* resolution method;
* creation timestamp;
* last verified timestamp.

## 14.4 Evidence Nodes

For inferred concepts and decisions, use explicit `Evidence` nodes.

Example:

```text
Concept: Write-Ahead Logging
    SUPPORTED_BY
Evidence:
    repository = PetDB
    file = engine/wal.go
    lines = 41–127
    commit = abc123
    excerpt_hash = ...
    extractor = concept-miner
    confidence = 0.94
```

This is preferable to attaching large excerpts directly to concept relationships.

## 14.5 Evidence Validity

Evidence becomes stale when:

* its source file changes;
* referenced lines no longer exist;
* the source symbol is removed;
* the semantic extractor version changes;
* the repository is rebuilt.

Stale evidence should be revalidated or marked inactive.

---

# 15. Documentation and Decision Extraction

## 15.1 Documentation Structure

Markdown documents should be parsed into:

```text
Document
    ↓
Section
    ↓
Subsection
    ↓
Chunk
```

Each chunk retains:

* heading path;
* line range;
* content hash;
* code blocks;
* links;
* referenced files;
* referenced symbols.

## 15.2 Deterministic Extraction

Deterministic rules should first detect:

* headings;
* lists;
* tables;
* code blocks;
* ADR structure;
* explicit “decision,” “context,” and “consequences” sections;
* benchmark units;
* file paths;
* symbol names;
* issue and commit references.

## 15.3 LLM-Assisted Extraction

An LLM may extract:

* architectural concepts;
* decisions;
* alternatives;
* rationale;
* constraints;
* tradeoffs;
* assumptions;
* requirements.

The LLM must return structured output.

Example:

```json
{
  "decision": "Use Go rather than Rust",
  "status": "accepted",
  "rationale": [
    "Faster implementation",
    "Simpler concurrency model",
    "Better fit for project timeline"
  ],
  "alternatives": [
    "Rust"
  ],
  "concepts": [
    "memory safety",
    "concurrency",
    "developer velocity"
  ],
  "evidence_ranges": [
    {
      "start_line": 30,
      "end_line": 49
    }
  ],
  "confidence": 0.88
}
```

## 15.4 Review State

Semantic entities have:

```text
inferred
confirmed
rejected
superseded
stale
```

Version 1 may leave all generated concepts as inferred.

---

# 16. Dependency Extraction

## 16.1 Package Managers

Initial support should include:

* Go modules;
* npm;
* pnpm;
* Yarn;
* Python requirements;
* Poetry;
* Cargo only when Rust support is added;
* Gradle;
* Maven;
* CMake references where practical.

## 16.2 Dependency Nodes

A dependency includes:

* ecosystem;
* package name;
* version constraint;
* resolved version if available;
* direct or transitive status;
* development or production scope;
* source manifest;
* license if available.

## 16.3 Cross-Repository Dependencies

PetFolio should detect repository-to-repository relationships through:

* Go `replace` directives;
* local package references;
* Git dependencies;
* submodules;
* documented architecture links;
* explicit user configuration.

Example:

```text
jMessage Repository
    DEPENDS_ON
PetDB Repository
```

---

# 17. Git and Engineering-History Model

## 17.1 Commit Ingestion

Store:

* SHA;
* author;
* committer;
* message;
* timestamp;
* parents;
* changed paths;
* additions;
* deletions;
* associated branch;
* associated pull request;
* issue references.

## 17.2 Symbol-Level History

When possible, calculate:

```text
Commit INTRODUCES Symbol
Commit MODIFIES Symbol
Commit REMOVES Symbol
Commit RENAMES Symbol
Commit MOVES Symbol
```

This can be derived by comparing normalized symbol sets between indexed revisions.

## 17.3 History Scope

Version 1 does not need to parse the complete source tree at every commit.

Instead:

* retain commit metadata;
* retain current graph state;
* retain symbol-change events;
* retain selected historical evidence.

## 17.4 Releases

Releases connect to:

* commits;
* milestones;
* features;
* benchmarks;
* documentation;
* decisions.

---

# 18. Semantic Concept Model

## 18.1 Initial Concept Taxonomy

Example concepts:

### Storage

* write-ahead logging;
* LSM tree;
* Bloom filter;
* compaction;
* caching;
* indexing;
* crash recovery;
* durability;
* consistency.

### Distributed and Concurrent Systems

* idempotency;
* retries;
* producer-consumer;
* asynchronous processing;
* backpressure;
* heartbeats;
* leader election;
* work queues;
* synchronization;
* eventual consistency.

### Backend

* authentication;
* authorization;
* rate limiting;
* WebSockets;
* REST APIs;
* background jobs;
* object storage;
* database migrations.

### Embedded

* interrupts;
* PWM;
* UART;
* I2C;
* real-time scheduling;
* PID control;
* telemetry;
* sensor fusion.

### Frontend

* optimistic UI;
* offline outbox;
* caching;
* state management;
* accessibility;
* responsive design.

## 18.2 Concept Detection

Concepts may be detected through:

1. explicit documentation;
2. dependency usage;
3. symbol naming;
4. structural code patterns;
5. code comments;
6. commit messages;
7. LLM-assisted evidence classification.

## 18.3 Concept Confidence

Each concept relationship must include confidence and evidence count.

Example:

```text
PetDB IMPLEMENTS Write-Ahead Logging
confidence = 0.98
evidence_count = 8
status = confirmed
```

## 18.4 Cross-Repository Concepts

Concept nodes should be shared across projects.

Example:

```text
Idempotency
├── IMPLEMENTED_BY → jMessage Send Path
├── IMPLEMENTED_BY → jMessage Upload Completion
└── IMPLEMENTED_BY → PetDB Replay Operation
```

---

# 19. Vector and Text Index

## 19.1 Why a Secondary Retrieval Store Exists

Neo4j is the structural source of truth.

PostgreSQL stores search-oriented representations such as:

* documentation chunks;
* code excerpts;
* symbol summaries;
* commit-message chunks;
* concept summaries;
* embeddings;
* full-text indexes.

## 19.2 Search Documents

Each indexed search document includes:

* document ID;
* entity ID;
* entity type;
* repository ID;
* project ID;
* text;
* content hash;
* source commit;
* source file;
* line range;
* embedding;
* metadata;
* active status.

## 19.3 Embedding Targets

Generate embeddings for:

* documentation chunks;
* symbol signatures and summaries;
* architectural component summaries;
* concepts;
* decisions;
* commit messages;
* benchmark descriptions.

Avoid embedding entire large files as a single record.

## 19.4 Embedding Versioning

Each embedding record includes:

* model;
* model version;
* dimension;
* generation timestamp;
* source content hash.

Changing the embedding model triggers re-embedding, not a complete graph rebuild.

---

# 20. Retrieval Architecture

## 20.1 Retrieval Pipeline

```text
User Question
    ↓
Intent Classification
    ↓
Named Entity and Concept Extraction
    ↓
Candidate Entity Search
    ↓
Graph Query Planning
    ↓
Deterministic Traversal
    ↓
Semantic Retrieval
    ↓
Evidence Expansion
    ↓
Deduplication and Ranking
    ↓
Context Assembly
    ↓
LLM Synthesis
    ↓
Citation Validation
    ↓
Grounded Answer
```

## 20.2 Query Intents

Initial intents:

```text
project_overview
architecture_explanation
symbol_lookup
concept_search
cross_project_comparison
engineering_history
technology_usage
skill_evidence
decision_rationale
dependency_trace
implementation_explanation
```

## 20.3 Entity Resolution for Questions

The retrieval engine should identify:

* project names;
* repository names;
* technologies;
* concepts;
* file paths;
* symbols;
* subsystems;
* commits;
* time ranges.

Candidate resolution uses:

1. exact names;
2. aliases;
3. full-text search;
4. vector similarity;
5. graph context.

## 20.4 Query Planning

The system should use predefined traversal templates for common intents.

Example: architecture explanation

```text
Project
    → HAS_SUBSYSTEM
    → CONTAINS
    → IMPLEMENTED_BY
    → DEFINES
    → DOCUMENTED_BY
```

Example: concept search

```text
Concept
    ← IMPLEMENTS
    Project or Symbol
    → SUPPORTED_BY
    Evidence
```

## 20.5 Cypher Generation

Version 1 should prioritize parameterized query templates rather than unrestricted LLM-generated Cypher.

The LLM may select:

* intent;
* entities;
* filters;
* traversal depth.

The backend maps these to validated queries.

## 20.6 Hybrid Retrieval

Graph retrieval supplies structural relevance.

Vector and full-text retrieval supply semantic recall.

Example:

```text
Graph:
    PetDB → Recovery Subsystem → WAL Component

Vector:
    Documentation chunks discussing replay and crash recovery

Text:
    Exact matches for Recover, Replay, WAL
```

Results are merged into a common evidence model.

## 20.7 Evidence Ranking

Possible ranking signals:

* exact entity match;
* graph distance;
* provenance confidence;
* semantic similarity;
* text match score;
* source recency;
* evidence type;
* current or stale status;
* query intent relevance;
* diversity.

## 20.8 Evidence Budget

The context builder must enforce limits.

Suggested process:

1. include primary entities;
2. include direct supporting evidence;
3. include relevant source excerpts;
4. include documentation;
5. include commit or decision evidence;
6. remove duplicates;
7. trim low-value context.

---

# 21. LLM Architecture

## 21.1 Provider Abstraction

The gateway should support:

* OpenAI;
* Anthropic;
* local OpenAI-compatible models.

Example interface:

```go
type LLMProvider interface {
    GenerateAnswer(
        ctx context.Context,
        request GroundedAnswerRequest,
    ) (GroundedAnswerResponse, error)
}
```

## 21.2 LLM Input

The LLM receives:

* normalized user question;
* resolved entities;
* graph paths;
* evidence records;
* code excerpts;
* documentation excerpts;
* provenance;
* answer instructions.

It does not receive unrestricted repository access.

## 21.3 Answer Contract

The response should include:

```json
{
  "answer": "PetDB recovers by replaying durable WAL frames...",
  "citations": [
    {
      "evidence_id": "evidence-123",
      "repository": "PetDB",
      "file": "engine/recovery.go",
      "start_line": 42,
      "end_line": 96,
      "commit": "abc123"
    }
  ],
  "entities": [
    "project-petdb",
    "concept-write-ahead-log",
    "function-replay"
  ],
  "confidence": 0.91,
  "limitations": []
}
```

## 21.4 Citation Validation

Before returning an answer:

* every citation must reference retrieved evidence;
* every cited file must belong to the resolved repository;
* line ranges must be valid for the indexed commit;
* unsupported citations must be removed;
* claims without supporting evidence should be qualified or omitted.

## 21.5 Refusal and Insufficient Evidence

When retrieval does not find enough support, PetFolio should answer:

> The indexed graph does not contain enough evidence to answer this reliably.

It should not substitute generic LLM knowledge unless explicitly requested.

---

# 22. API Design

## 22.1 Repository Endpoints

```http
GET /api/v1/repositories
POST /api/v1/repositories
GET /api/v1/repositories/{repository_id}
POST /api/v1/repositories/{repository_id}/sync
POST /api/v1/repositories/{repository_id}/rebuild
GET /api/v1/repositories/{repository_id}/sync-status
DELETE /api/v1/repositories/{repository_id}
```

## 22.2 Project Endpoints

```http
GET /api/v1/projects
GET /api/v1/projects/{project_id}
GET /api/v1/projects/{project_id}/architecture
GET /api/v1/projects/{project_id}/technologies
GET /api/v1/projects/{project_id}/concepts
GET /api/v1/projects/{project_id}/history
```

## 22.3 Graph Endpoints

```http
POST /api/v1/graph/query
GET /api/v1/entities/{entity_id}
GET /api/v1/entities/{entity_id}/neighbors
GET /api/v1/entities/{entity_id}/evidence
GET /api/v1/entities/{entity_id}/history
```

The public API should expose validated graph projections rather than arbitrary Cypher.

## 22.4 Search Endpoints

```http
GET /api/v1/search
GET /api/v1/search/symbols
GET /api/v1/search/concepts
GET /api/v1/search/files
```

## 22.5 Chat Endpoint

```http
POST /api/v1/chat
```

Request:

```json
{
  "question": "How does PetDB recover after crashes?",
  "project_ids": [
    "project-petdb"
  ],
  "conversation_id": "optional-uuid"
}
```

Response:

```json
{
  "answer": "...",
  "citations": [],
  "retrieved_entities": [],
  "graph_paths": [],
  "confidence": 0.92,
  "limitations": []
}
```

## 22.6 Visualization Endpoints

```http
GET /api/v1/views/portfolio
GET /api/v1/views/architecture/{project_id}
GET /api/v1/views/code/{file_id}
GET /api/v1/views/evolution/{project_id}
GET /api/v1/views/concept/{concept_id}
```

---

# 23. Frontend Views

## 23.1 Portfolio View

Displays:

```text
Projects
    ↓
Domains
    ↓
Technologies
    ↓
Concepts
    ↓
Skills
```

Users can filter by:

* language;
* technology;
* domain;
* project;
* concept;
* repository status.

## 23.2 Architecture View

Displays:

```text
Subsystem
    ↓
Component
    ↓
Module
    ↓
File
```

The layout should hide symbol-level noise unless expanded.

## 23.3 Code View

Displays:

```text
File
    ↓
Functions
    ↓
Calls
    ↓
Referenced Types
```

## 23.4 Concept View

Displays every implementation of a concept across projects.

Example:

```text
Message Durability
├── PetDB WAL
├── jMessage durable send-before-ack
├── IndexedDB outbox
└── sync replay
```

## 23.5 Evolution View

Displays:

```text
Issue
    ↓
Pull Request
    ↓
Commit
    ↓
Changed Component
    ↓
Release
```

## 23.6 Chat View

The chat interface should show:

* answer;
* cited files;
* highlighted graph nodes;
* retrieved paths;
* source excerpts;
* confidence and limitations.

Selecting a citation should focus the corresponding graph entity.

## 23.7 Repository Status View

Displays:

* indexed commit;
* target commit;
* current status;
* parser versions;
* last sync;
* last webhook;
* last reconciliation;
* errors;
* pending enrichment.

---

# 24. Graph Visualization Strategy

## 24.1 Graph Projections

The frontend should not render the full graph.

The backend returns a projection based on:

* selected root entity;
* view type;
* relationship allowlist;
* depth;
* node limit;
* relevance score.

## 24.2 Node Clustering

Large views should cluster:

* files by module;
* symbols by file;
* dependencies by ecosystem;
* commits by release;
* concepts by domain.

## 24.3 Progressive Expansion

Initial view:

```text
Project
    ↓
Subsystem
    ↓
Component
```

User expansion reveals:

```text
Module
    ↓
File
    ↓
Symbol
```

## 24.4 Visual Encoding

Node appearance should communicate:

* entity type;
* confidence;
* stale status;
* source repository;
* inferred versus parser-derived status.

Do not use colour as the only indicator.

---

# 25. Data Model Outside Neo4j

## 25.1 PostgreSQL Responsibilities

PostgreSQL stores:

* repository registry;
* synchronization jobs;
* webhook delivery records;
* parser version state;
* search documents;
* embeddings;
* LLM conversations;
* model usage;
* audit logs;
* application configuration.

## 25.2 Neo4j Responsibilities

Neo4j stores:

* engineering entities;
* structural relationships;
* semantic relationships;
* history relationships;
* provenance links;
* portfolio graph.

## 25.3 Git Repository Storage

A local clone or bare mirror is retained for each indexed repository.

Suggested structure:

```text
/data/repositories/{repository_id}.git
```

Use bare mirrors when worktree operations are not required.

---

# 26. Synchronization Data Model

## 26.1 Repository Registry Table

Example:

```sql
CREATE TABLE repositories (
    id UUID PRIMARY KEY,
    github_repository_id BIGINT NOT NULL UNIQUE,
    github_installation_id BIGINT,
    owner TEXT NOT NULL,
    name TEXT NOT NULL,
    default_branch TEXT NOT NULL,
    indexed_branch TEXT NOT NULL,
    indexed_commit CHAR(40),
    target_commit CHAR(40),
    status TEXT NOT NULL,
    parser_config JSONB NOT NULL,
    graph_schema_version TEXT NOT NULL,
    semantic_extractor_version TEXT NOT NULL,
    last_webhook_at TIMESTAMPTZ,
    last_sync_at TIMESTAMPTZ,
    last_reconciled_at TIMESTAMPTZ,
    last_error TEXT,
    rebuild_required BOOLEAN NOT NULL DEFAULT FALSE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
```

## 26.2 Synchronization Job Table

```sql
CREATE TABLE sync_jobs (
    id UUID PRIMARY KEY,
    repository_id UUID NOT NULL REFERENCES repositories(id),
    indexed_commit CHAR(40),
    target_commit CHAR(40) NOT NULL,
    fencing_token BIGINT,
    stage TEXT NOT NULL,
    status TEXT NOT NULL,
    attempt INTEGER NOT NULL DEFAULT 1,
    changed_file_count INTEGER,
    parsed_file_count INTEGER,
    mutation_count INTEGER,
    started_at TIMESTAMPTZ,
    completed_at TIMESTAMPTZ,
    heartbeat_at TIMESTAMPTZ,
    error_code TEXT,
    error_message TEXT,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
```

## 26.3 Webhook Delivery Table

Store delivery IDs to prevent duplicate processing.

```sql
CREATE TABLE webhook_deliveries (
    delivery_id TEXT PRIMARY KEY,
    event_type TEXT NOT NULL,
    repository_id UUID,
    payload_hash TEXT NOT NULL,
    received_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    processed_at TIMESTAMPTZ
);
```

---

# 27. Neo4j Constraints and Indexes

Examples:

```cypher
CREATE CONSTRAINT repository_id_unique IF NOT EXISTS
FOR (n:Repository)
REQUIRE n.id IS UNIQUE;

CREATE CONSTRAINT file_id_unique IF NOT EXISTS
FOR (n:File)
REQUIRE n.id IS UNIQUE;

CREATE CONSTRAINT symbol_id_unique IF NOT EXISTS
FOR (n:Symbol)
REQUIRE n.id IS UNIQUE;

CREATE CONSTRAINT concept_id_unique IF NOT EXISTS
FOR (n:Concept)
REQUIRE n.id IS UNIQUE;

CREATE INDEX file_path_index IF NOT EXISTS
FOR (n:File)
ON (n.repositoryId, n.path);

CREATE INDEX symbol_qualified_name_index IF NOT EXISTS
FOR (n:Symbol)
ON (n.repositoryId, n.qualifiedName);

CREATE FULLTEXT INDEX entity_search IF NOT EXISTS
FOR (n:Project|Repository|File|Symbol|Concept|Technology|Decision)
ON EACH [n.name, n.qualifiedName, n.description];
```

---

# 28. Failure Handling

## 28.1 Webhook Failure

Webhook handling should:

* validate signature;
* persist delivery record;
* acknowledge quickly;
* process asynchronously;
* reject duplicate delivery IDs.

## 28.2 Repository Fetch Failure

Retry:

* network errors;
* rate limits;
* temporary GitHub failures.

Do not retry indefinitely for:

* revoked access;
* deleted repository;
* unsupported repository size;
* invalid credentials.

## 28.3 Parse Failure

A single unsupported or malformed file should not fail the entire repository sync.

The system should:

* record file-level error;
* preserve prior graph state for that file where appropriate;
* continue processing other files;
* mark repository sync as partially successful;
* expose the error.

## 28.4 Graph Mutation Failure

Do not advance the repository checkpoint.

Retry the mutation transaction or entire synchronization stage.

## 28.5 Semantic Enrichment Failure

Structural graph synchronization may still complete.

Mark semantic nodes as stale or pending.

## 28.6 LLM Failure

Return retrieved evidence even when answer generation fails.

The graph remains useful without the LLM.

---

# 29. Security

## 29.1 GitHub Authentication

Production should use a GitHub App with minimum permissions.

Potential permissions:

* repository metadata: read;
* contents: read;
* pull requests: read;
* issues: read;
* checks or actions: not required initially.

## 29.2 Webhook Validation

Validate:

* HMAC signature;
* event type;
* delivery ID;
* repository authorization;
* payload size.

## 29.3 Secret Handling

Never store:

* GitHub tokens in Neo4j;
* raw access tokens in logs;
* repository secrets;
* `.env` contents;
* private keys.

## 29.4 Repository Content Filtering

Exclude common secret and generated paths:

```text
.env
.env.*
*.pem
*.key
node_modules/
vendor/
dist/
build/
coverage/
.git/
```

A secret scanner should inspect extracted snippets before they are sent to an external LLM.

## 29.5 LLM Data Boundary

Before sending evidence to a hosted LLM:

* remove detected secrets;
* enforce repository access policy;
* remove unsupported binary content;
* cap excerpt size;
* record provider and model;
* allow local-only mode.

## 29.6 Query Isolation

Version 1 is single-user, but all graph queries should still include an owner or graph-scope identifier to make future multi-user support possible.

---

# 30. Observability

## 30.1 Structured Logs

Include:

* request ID;
* repository ID;
* synchronization job ID;
* webhook delivery ID;
* indexed commit;
* target commit;
* parser version;
* graph schema version;
* stage;
* duration;
* error code.

## 30.2 Metrics

### Synchronization

* webhook count;
* duplicate webhook count;
* queue delay;
* sync duration;
* changed files;
* parsed files;
* graph mutations;
* retry rate;
* reconciliation lag;
* indexed-commit lag.

### Parsing

* files by language;
* parse duration;
* syntax error rate;
* symbols extracted;
* unresolved references;
* identity match rate;
* rename-confidence distribution.

### Graph

* node count by type;
* edge count by type;
* mutation duration;
* transaction failures;
* stale evidence count.

### Retrieval

* query latency;
* graph traversal latency;
* vector search latency;
* evidence count;
* context size;
* citation validation failures;
* insufficient-evidence rate.

### LLM

* provider;
* model;
* latency;
* input tokens;
* output tokens;
* estimated cost;
* error rate.

---

# 31. Testing Strategy

## 31.1 Unit Tests

Test:

* webhook verification;
* debounce logic;
* lock fencing;
* diff classification;
* language detection;
* Tree-sitter visitors;
* normalized symbol output;
* stable ID generation;
* rename matching;
* mutation generation;
* evidence ranking;
* citation validation;
* context-budget enforcement.

## 31.2 Parser Fixtures

Each supported language should include fixtures for:

* functions;
* methods;
* classes or structs;
* interfaces;
* imports;
* nested declarations;
* comments;
* syntax errors;
* generated code;
* unusual formatting.

## 31.3 Golden Graph Tests

For a fixed repository fixture:

1. ingest repository;
2. export canonical graph projection;
3. compare with expected result.

## 31.4 Incremental Synchronization Tests

Test:

### File Modification

* modify function body;
* preserve symbol identity;
* update source hash;
* retain history.

### Function Rename

* rename function;
* preserve identity when confidence is high;
* create alias.

### File Move

* move source file;
* preserve logical file identity;
* reconnect containment.

### Symbol Deletion

* remove symbol from current graph;
* preserve historical commit relationship.

### Missed Webhook

* update remote head;
* run reconciliation;
* enqueue synchronization.

### Concurrent Pushes

* receive targets B, C, and D;
* ensure one active worker;
* synchronize A to D.

### Parser Upgrade

* mark affected repositories for rebuild;
* reindex with new version.

## 31.5 Retrieval Tests

Create canonical questions:

* How does PetDB recover after crashes?
* Which projects use Go?
* Where is idempotency implemented?
* How are jMessage and PetDB connected?
* Why was Go chosen over Rust?

Validate:

* correct entity resolution;
* expected graph paths;
* expected evidence;
* no unrelated repositories;
* valid citations;
* explicit insufficiency when evidence is missing.

## 31.6 LLM Grounding Tests

Use mocked LLM responses to verify:

* unsupported citations are removed;
* evidence IDs remain valid;
* answer metadata is preserved;
* missing evidence produces limitations;
* no repository-direct access occurs.

## 31.7 End-to-End Test

```text
Register Repository
    ↓
Initial Index
    ↓
Explore Project Graph
    ↓
Ask Grounded Question
    ↓
Push Source Change
    ↓
Receive Webhook
    ↓
Incremental Sync
    ↓
Ask Same Question
    ↓
Observe Updated Evidence
```

---

# 32. Success Metrics

## 32.1 Synchronization

| Metric                            |                   Initial target |
| --------------------------------- | -------------------------------: |
| Duplicate webhook safety          |                             100% |
| Successful incremental sync rate  |                            ≥ 99% |
| Missed-webhook recovery           | 100% during reconciliation tests |
| Repository checkpoint correctness |                             100% |
| One active worker per repository  |                             100% |
| Modified files reparsed correctly |            100% in fixture suite |
| Unchanged files avoided           |                            ≥ 95% |

## 32.2 Parsing

| Metric                                       | Initial target |
| -------------------------------------------- | -------------: |
| Supported fixture parse success              |          ≥ 98% |
| Stable symbol identity after body-only edits |          ≥ 99% |
| Stable identity after file rename            |          ≥ 95% |
| Exact local reference resolution             |          ≥ 95% |
| Parse failure isolation                      |           100% |

## 32.3 Retrieval

| Metric                          |          Initial target |
| ------------------------------- | ----------------------: |
| Known-project entity resolution |                   ≥ 95% |
| Citation validity               |                    100% |
| Retrieved evidence precision    | ≥ 85% on evaluation set |
| Unsupported-answer rate         |                    < 5% |
| Insufficient-evidence detection |                   ≥ 90% |
| p95 retrieval latency           |             < 2 seconds |

## 32.4 Graph Update Performance

Initial personal-project target:

| Repository change            |                                Target |
| ---------------------------- | ------------------------------------: |
| 1–5 changed files            | < 10 seconds excluding LLM enrichment |
| 6–50 changed files           |                          < 45 seconds |
| Full medium repository index |                           < 5 minutes |
| Graph query p95              |             < 500 ms for common views |

## 32.5 User Experience

| Metric                           | Initial target |
| -------------------------------- | -------------: |
| Initial portfolio graph load     |    < 2 seconds |
| Node expansion p95               |       < 500 ms |
| Chat answer with retrieval       |   < 10 seconds |
| Source navigation success        |           100% |
| Stale synchronization visibility |           100% |

---

# 33. Delivery Roadmap

## Milestone 1: Repository Registry and GitHub Integration

Deliverables:

* GitHub App or token-based local integration;
* repository registration;
* webhook validation;
* repository registry;
* initial clone or mirror;
* sync-status API.

## Milestone 2: Single-Language Initial Index

Start with Go.

Deliverables:

* Tree-sitter Go parser;
* repository, directory, file, package, function, method, struct, and interface nodes;
* containment relationships;
* Neo4j constraints;
* full initial repository ingestion.

## Milestone 3: Incremental Synchronization

Deliverables:

* indexed and target commits;
* webhook debouncing;
* repository locks;
* Git diff pipeline;
* changed-file reparsing;
* transactional graph updates;
* daily reconciliation.

## Milestone 4: Stable Identity and History

Deliverables:

* stable file IDs;
* stable symbol IDs;
* rename detection;
* symbol-change events;
* commit-to-file relationships;
* commit-to-symbol relationships.

## Milestone 5: Additional Languages

Recommended order:

1. TypeScript and JavaScript;
2. Python;
3. C and C++;
4. Kotlin.

Each adapter must use the normalized intermediate representation.

## Milestone 6: Documentation Graph

Deliverables:

* Markdown parser;
* document and section nodes;
* source references;
* documentation search;
* symbol and file linking.

## Milestone 7: Search and Vector Retrieval

Deliverables:

* PostgreSQL search-document index;
* full-text search;
* embeddings;
* pgvector;
* hybrid evidence retrieval.

## Milestone 8: Grounded Chat

Deliverables:

* intent detection;
* entity resolution;
* traversal templates;
* evidence assembly;
* LLM provider abstraction;
* citation validation.

## Milestone 9: Graph Visualization

Deliverables:

* portfolio view;
* architecture view;
* code view;
* graph expansion;
* chat-to-graph highlighting.

## Milestone 10: Concept and Decision Extraction

Deliverables:

* initial concept taxonomy;
* evidence-backed concept extraction;
* design-decision extraction;
* confidence and review state;
* cross-project concept view.

## Milestone 11: Engineering-History View

Deliverables:

* issue, pull request, commit, and release ingestion;
* evolution graph;
* feature-to-commit relationships;
* release timeline.

## Milestone 12: Product Hardening

Deliverables:

* metrics;
* tracing;
* retry policies;
* secret filtering;
* parser failure isolation;
* benchmark suite;
* deployment;
* end-to-end demonstration.

---

# 34. Recommended MVP Scope

The first credible MVP should support:

* one GitHub user;
* public repositories and selected private repositories;
* Go and TypeScript;
* repository registration;
* full initial indexing;
* incremental synchronization from push webhooks;
* repository, file, module, and symbol graph;
* commit-to-file history;
* documentation chunks;
* project and architecture graph views;
* hybrid retrieval;
* grounded chat with source citations.

The MVP should defer:

* automatic Jira ingestion;
* full temporal graph replay;
* advanced architectural concept mining;
* team graphs;
* recruiter mode;
* automatic skill scoring;
* all supported languages;
* perfect cross-language call graphs.

---

# 35. Future Extensions

## 35.1 Higher-Level Architectural Inference

Infer:

* subsystems;
* components;
* data flows;
* architectural boundaries;
* reliability mechanisms;
* patterns;
* tradeoffs.

Example:

```text
PetDB
    HAS_SUBSYSTEM → Recovery
    IMPLEMENTS → Write-Ahead Logging
    USES_PATTERN → Append-Only Log
```

## 35.2 Temporal Graph

Represent graph state over time.

Possible capabilities:

* replay architecture at a historical commit;
* compare releases;
* identify concept introduction;
* visualize subsystem growth;
* trace technical-debt evolution.

## 35.3 Team Graph

Combine graphs from multiple engineers while preserving:

* ownership;
* authorship;
* repository permissions;
* contribution evidence.

## 35.4 Issue Tracker Integration

Add:

* Jira;
* Linear;
* GitHub Projects.

Relationships:

```text
Issue IMPLEMENTED_BY Commit
Issue AFFECTS Component
Epic DELIVERS Feature
```

## 35.5 Skill Evidence

Answer:

> Show evidence that this engineer understands distributed systems.

Traversal:

```text
Skill
    ← DEMONSTRATES
Engineer
    → OWNS
Project
    → IMPLEMENTS
Concept
    → SUPPORTED_BY
Evidence
```

## 35.6 Recruiter Mode

Generate concise, source-backed portfolio narratives.

Example:

> Built PetDB, a Go LSM storage engine implementing WAL-based durability, skip-list memtables, Bloom filters, SSTables, caching, and compaction.

Each claim links to graph evidence.

## 35.7 Engineering Similarity

Find projects or components that implement similar concepts using:

* shared graph neighborhoods;
* concept overlap;
* semantic embeddings;
* dependency patterns.

## 35.8 Local-Only Mode

Allow all parsing, embeddings, retrieval, and LLM inference to run locally for sensitive repositories.

---

# 36. Risks and Mitigations

## 36.1 Graph Explosion

**Risk:** Storing every syntax element creates excessive nodes.

**Mitigation:**

* exclude local variables by default;
* avoid storing every AST node;
* cluster graph views;
* retain only meaningful relationships;
* make extraction depth configurable.

## 36.2 Inaccurate Call Graphs

**Risk:** Dynamic dispatch and weak type information reduce resolution accuracy.

**Mitigation:**

* store confidence;
* distinguish exact and probable edges;
* avoid presenting uncertain edges as facts;
* add language-server integration later.

## 36.3 Identity Drift

**Risk:** Renames and moves generate duplicate entities.

**Mitigation:**

* stable IDs;
* Git rename evidence;
* AST hashes;
* alias tracking;
* confidence thresholds;
* explicit ambiguous rename relationships.

## 36.4 LLM Hallucination

**Risk:** Generated answers make claims not present in evidence.

**Mitigation:**

* retrieval-first architecture;
* structured evidence input;
* citation validation;
* insufficient-evidence responses;
* no unrestricted repository access.

## 36.5 Synchronization Corruption

**Risk:** Failed jobs advance checkpoints or partially update graph state.

**Mitigation:**

* repository locks;
* fencing tokens;
* transactional graph mutations;
* checkpoint advancement after success;
* audit records;
* reconciliation.

## 36.6 Cost

**Risk:** Repeated semantic enrichment and LLM usage become expensive.

**Mitigation:**

* content-hash caching;
* incremental enrichment;
* local embeddings;
* small-model routing;
* user-controlled regeneration;
* semantic work only for affected graph regions.

---

# 37. Final Acceptance Criteria

PetFolio Version 1 is complete when:

1. a GitHub repository can be registered;
2. the repository can be cloned or mirrored;
3. supported source files are parsed with Tree-sitter;
4. repositories, files, modules, and symbols appear in Neo4j;
5. every extracted entity includes provenance;
6. the indexed commit is recorded;
7. a push webhook updates the target commit;
8. repeated webhooks are debounced;
9. only one synchronization worker mutates a repository at a time;
10. changed files are reparsed incrementally;
11. stable symbol identities survive body-only edits;
12. file renames preserve identity when confidently detected;
13. failed graph updates do not advance the checkpoint;
14. daily reconciliation detects missed updates;
15. documentation is indexed by section and chunk;
16. structural and semantic search can retrieve evidence;
17. chat questions are resolved through graph-grounded retrieval;
18. answers cite source files and commits;
19. unsupported questions return an explicit limitation;
20. portfolio, architecture, and code graph views are available;
21. synchronization and retrieval metrics are observable;
22. the full system is deployable with Docker;
23. an end-to-end demonstration shows the graph updating after a repository push.

---

# 38. Technical Differentiation

PetFolio is differentiated from conventional code assistants in four ways.

## Structured Program Knowledge

Source code is represented as entities and relationships rather than only text chunks.

## Incremental Synchronization

The graph remains current through repository-level checkpointing, change detection, stable identity, and targeted reparsing.

## Explicit Provenance

Every important claim can be traced to a repository, file, commit, extractor, and evidence range.

## Portfolio-Level Semantics

The system connects concepts, decisions, technologies, skills, and implementations across repositories.

The core product is therefore not merely:

> Ask questions about a repository.

It is:

> Explore and query a continuously synchronized map of everything you have engineered.

---

# 39. Product Identity

## Name

**PetFolio**

## Recommended Tagline

**A living knowledge graph of your engineering portfolio.**

Alternative:

**Explore your work as one connected engineering system.**
