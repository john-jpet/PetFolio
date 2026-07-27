import { useState } from "react";
import { api, type ChatResponse, type Citation } from "../api";

interface Props {
  repositoryId: string;
  onCitationsChange: (entityIds: string[]) => void;
}

/** Questions from the spec's own canonical set (§31.5). */
const SUGGESTIONS = [
  "How does PetDB recover after crashes?",
  "What does the bloom filter do?",
  "How does compaction pick tables?",
  "Where is Replay defined?",
];

export function ChatView({ repositoryId, onCitationsChange }: Props) {
  const [question, setQuestion] = useState("");
  const [response, setResponse] = useState<ChatResponse | null>(null);
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [openEvidence, setOpenEvidence] = useState<string | null>(null);

  async function ask(q: string) {
    if (!q.trim() || loading) return;
    setLoading(true);
    setError(null);
    setResponse(null);
    onCitationsChange([]);
    try {
      const r = await api.chat(q, repositoryId);
      // Normalize on arrival so every render path can assume arrays. Belt and
      // braces alongside the server-side fix: a single null here blanks the
      // whole component tree.
      const safe: ChatResponse = {
        ...r,
        citations: r.citations ?? [],
        evidence: r.evidence ?? [],
        graph_paths: r.graph_paths ?? [],
        limitations: r.limitations ?? [],
        retrieved_entities: r.retrieved_entities ?? [],
      };
      setResponse(safe);
      onCitationsChange(safe.citations.map((c) => c.evidence_id));
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
    } finally {
      setLoading(false);
    }
  }

  function focusCitation(c: Citation) {
    onCitationsChange([c.evidence_id]);
    setOpenEvidence(c.evidence_id);
  }

  const refused =
    response?.answer.startsWith("The indexed graph does not contain enough") ??
    false;

  return (
    <div className="chat">
      <form
        className="chat-input"
        onSubmit={(e) => {
          e.preventDefault();
          ask(question);
        }}
      >
        <input
          value={question}
          onChange={(e) => setQuestion(e.target.value)}
          placeholder="Ask about this repository…"
          aria-label="Question"
        />
        <button type="submit" disabled={loading || !question.trim()}>
          {loading ? "…" : "Ask"}
        </button>
      </form>

      <div className="suggestions">
        {SUGGESTIONS.map((s) => (
          <button
            key={s}
            className="chip"
            onClick={() => {
              setQuestion(s);
              ask(s);
            }}
            disabled={loading}
          >
            {s}
          </button>
        ))}
      </div>

      {error && <div className="error">Request failed: {error}</div>}

      {response && (
        <div className="answer">
          <div className="answer-meta">
            <span className="badge">{response.intent}</span>
            <span className={`badge ${response.mode === "mock" ? "warn" : ""}`}>
              {response.mode === "mock" ? "mock — no model called" : response.model}
            </span>
            <span className="badge">
              confidence {(response.confidence * 100).toFixed(0)}%
            </span>
            {response.usage.dropped_citations > 0 && (
              <span className="badge danger">
                {response.usage.dropped_citations} unsupported citation(s) removed
              </span>
            )}
          </div>

          <p className={refused ? "answer-text refused" : "answer-text"}>
            {response.answer}
          </p>

          {response.citations.length > 0 && (
            <>
              <h3>Citations</h3>
              <ul className="citations">
                {response.citations.map((c) => (
                  <li key={c.evidence_id}>
                    <button
                      className="citation"
                      onClick={() => focusCitation(c)}
                      title="Focus this entity in the graph"
                    >
                      {c.file}:{c.start_line}–{c.end_line}
                      <span className="commit">@{c.commit.slice(0, 8)}</span>
                    </button>
                  </li>
                ))}
              </ul>
            </>
          )}

          {response.graph_paths.length > 0 && (
            <>
              <h3>Graph paths</h3>
              <ul className="paths">
                {response.graph_paths.slice(0, 8).map((p, i) => (
                  <li key={i}>
                    <code>{p.from}</code> —{p.relation}→ <code>{p.to}</code>
                  </li>
                ))}
              </ul>
            </>
          )}

          {response.evidence.length > 0 && (
            <>
              <h3>Evidence ({response.evidence.length})</h3>
              <ul className="evidence">
                {response.evidence.map((e) => (
                  <li key={e.evidence_id}>
                    <button
                      className="evidence-head"
                      onClick={() =>
                        setOpenEvidence(
                          openEvidence === e.evidence_id ? null : e.evidence_id,
                        )
                      }
                    >
                      <span className="etype">{e.type}</span>
                      <span className="ename">
                        {e.qualified_name || e.title}
                      </span>
                      <span className="eloc">
                        {e.file}
                        {e.start_line ? `:${e.start_line}` : ""}
                      </span>
                    </button>
                    {openEvidence === e.evidence_id && (
                      <div className="evidence-body">
                        <div className="why">
                          retrieved because: {e.why.join(" · ")}
                        </div>
                        <pre>{e.excerpt}</pre>
                      </div>
                    )}
                  </li>
                ))}
              </ul>
            </>
          )}

          {response.limitations.length > 0 && (
            <>
              <h3>Limitations</h3>
              <ul className="limitations">
                {response.limitations.map((l, i) => (
                  <li key={i}>{l}</li>
                ))}
              </ul>
            </>
          )}
        </div>
      )}
    </div>
  );
}
