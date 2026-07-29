import { useEffect, useState } from "react";
import {
  api,
  RateLimitError,
  type ChatQuota,
  type ChatResponse,
  type Citation,
} from "../api";

interface Props {
  repositoryId: string;
  repositoryName?: string;
  onCitationsChange: (entityIds: string[]) => void;
  /** Called when the user asks to see a citation in the graph. */
  onFocusCitation?: () => void;
}

/** Questions from the spec's own canonical set (§31.5). */
const PETDB_SUGGESTIONS = [
  "How does PetDB recover after crashes?",
  "What does the bloom filter do?",
  "How does compaction pick tables?",
  "Where is Replay defined?",
];

/**
 * Fallbacks for the other repositories: the canonical set names PetDB internals
 * and would only ever refuse elsewhere, which reads as a broken app rather than
 * a correct refusal.
 */
const GENERIC_SUGGESTIONS = [
  "What does this project do?",
  "How is the code organized?",
  "What are the main components?",
  "Where does execution start?",
];

export function ChatView({
  repositoryId,
  repositoryName,
  onCitationsChange,
  onFocusCitation,
}: Props) {
  const suggestions =
    repositoryName === "PetDB" ? PETDB_SUGGESTIONS : GENERIC_SUGGESTIONS;
  const [question, setQuestion] = useState("");
  const [response, setResponse] = useState<ChatResponse | null>(null);
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [openEvidence, setOpenEvidence] = useState<string | null>(null);
  const [quota, setQuota] = useState<ChatQuota>({});
  const [limited, setLimited] = useState<{ message: string; until: number } | null>(
    null,
  );
  const [now, setNow] = useState(() => Date.now());

  // Tick only while a cooldown is actually counting down.
  const cooldownLeft = limited ? Math.max(0, Math.ceil((limited.until - now) / 1000)) : 0;
  useEffect(() => {
    if (!limited || cooldownLeft <= 0) return;
    const t = setInterval(() => setNow(Date.now()), 500);
    return () => clearInterval(t);
  }, [limited, cooldownLeft]);

  // Once the wait is over the notice is stale — drop it rather than leave
  // "try again in 5s" on screen after the 5s have passed.
  useEffect(() => {
    if (limited && cooldownLeft <= 0) setLimited(null);
  }, [limited, cooldownLeft]);

  const blocked = cooldownLeft > 0;

  async function ask(q: string) {
    if (!q.trim() || loading || blocked) return;
    setLoading(true);
    setError(null);
    setResponse(null);
    onCitationsChange([]);
    try {
      const { response: r, quota: nextQuota } = await api.chat(q, repositoryId);
      setQuota(nextQuota);
      setLimited(null);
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
      if (e instanceof RateLimitError) {
        // A refusal is not a failure to report as one: show the limit, and
        // hold the controls until it can actually succeed again.
        setLimited({
          message: e.message,
          until: Date.now() + e.retryAfterSeconds * 1000,
        });
        setNow(Date.now());
        if (e.limitPerDay !== undefined || e.remaining !== undefined) {
          setQuota({ limit: e.limitPerDay, remaining: e.remaining });
        }
      } else {
        setError(e instanceof Error ? e.message : String(e));
      }
    } finally {
      setLoading(false);
    }
  }

  function focusCitation(c: Citation) {
    onCitationsChange([c.evidence_id]);
    setOpenEvidence(c.evidence_id);
    onFocusCitation?.();
  }

  const refused =
    response?.answer.startsWith("The indexed graph does not contain enough") ??
    false;

  // With no answer yet the prompt takes the pane rather than perching at the
  // top of an empty screen; once there is something to read it sits above it.
  const idle = !response && !error;

  return (
    <div className={idle ? "ask column empty" : "ask column"}>
      {idle && (
        <div className="ask-head">
          <h2>Ask {repositoryName ?? "this repository"}</h2>
          <p>Answers are drawn from the indexed graph, with citations.</p>
        </div>
      )}

      <form
        className="ask-form"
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
        <button type="submit" disabled={loading || blocked || !question.trim()}>
          {loading ? "…" : blocked ? `${cooldownLeft}s` : "Ask"}
        </button>
      </form>

      {idle && (
        <div className="suggestions">
          {suggestions.map((s) => (
            <button
              key={s}
              className="chip"
              onClick={() => {
                setQuestion(s);
                ask(s);
              }}
              disabled={loading || blocked}
            >
              {s}
            </button>
          ))}
        </div>
      )}

      {(quota.remaining !== undefined || limited) && (
        <div className={limited ? "quota limited" : "quota"} role="status">
          {limited ? (
            <>
              {limited.message}
              {/* A live count helps for a short cooldown; for a quota that
                  resets in hours the message already says when. */}
              {cooldownLeft > 0 && cooldownLeft <= 120 && <> ({cooldownLeft}s)</>}
            </>
          ) : (
            <>
              {quota.remaining} of {quota.limit} questions left today
            </>
          )}
        </div>
      )}

      {error && <div className="error">Request failed: {error}</div>}

      {response && (
        <div className="answer">
          <div className="answer-meta">
            <span className="tag">{response.intent}</span>
            <span className={`tag ${response.mode === "mock" ? "warn" : ""}`}>
              {response.mode === "mock" ? "mock · no model called" : response.model}
            </span>
            <span className="tag">
              {(response.confidence * 100).toFixed(0)}% confidence
            </span>
            {response.usage.dropped_citations > 0 && (
              <span className="tag danger">
                {response.usage.dropped_citations} unsupported citation
                {response.usage.dropped_citations === 1 ? "" : "s"} removed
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
                      title="Show this in the graph"
                    >
                      <span className="ename">
                        {c.file}:{c.start_line}–{c.end_line}
                      </span>
                      <span className="commit">{c.commit.slice(0, 7)}</span>
                    </button>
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
                      aria-expanded={openEvidence === e.evidence_id}
                    >
                      <span className="etype">{e.type}</span>
                      <span className="ename">{e.qualified_name || e.title}</span>
                      <span className="eloc">
                        {e.file}
                        {e.start_line ? `:${e.start_line}` : ""}
                      </span>
                    </button>
                    {openEvidence === e.evidence_id && (
                      <div className="evidence-body">
                        <div className="why">Retrieved: {e.why.join(" · ")}</div>
                        <pre>{e.excerpt}</pre>
                      </div>
                    )}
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
                    <code>{p.from}</code> →{p.relation}→ <code>{p.to}</code>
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
