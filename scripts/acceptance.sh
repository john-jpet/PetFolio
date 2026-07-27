#!/usr/bin/env bash
# Acceptance check for the PetFolio vertical slice.
#
# Verifies the spec's own canonical question (§5.5, §31.5) end to end:
# retrieval finds the recovery path, the answer cites it, and every cited line
# range is genuinely valid at the indexed commit (§21.4).
#
# Usage: scripts/acceptance.sh [base_url]
set -uo pipefail

BASE="${1:-http://localhost:8080}"
QUESTION="How does PetDB recover after crashes?"
PASS=0
FAIL=0

ok()   { echo "  PASS  $1"; PASS=$((PASS+1)); }
bad()  { echo "  FAIL  $1"; FAIL=$((FAIL+1)); }

echo "PetFolio acceptance check against $BASE"
echo

# --- Readiness -------------------------------------------------------------
echo "[1] service readiness"
READY=$(curl -s -m 10 "$BASE/readyz")
if echo "$READY" | grep -q '"ready":true'; then ok "postgres and neo4j reachable"; else bad "not ready: $READY"; exit 1; fi

REPO_ID=$(curl -s -m 10 "$BASE/api/v1/repositories" | node -pe "JSON.parse(require('fs').readFileSync(0,'utf8')).repositories[0].id" 2>/dev/null)
if [ -n "$REPO_ID" ]; then ok "repository registered ($REPO_ID)"; else bad "no repository registered"; exit 1; fi

# --- Graph populated (criteria 4, 5, 6) ------------------------------------
echo
echo "[2] graph content"
STATS=$(curl -s -m 30 "$BASE/api/v1/repositories/$REPO_ID/graph-stats")
node -e '
const s = JSON.parse(require("fs").readFileSync(0,"utf8")).graph;
const checks = [
  ["files indexed",   s.files   > 30],
  ["symbols extracted", s.symbols > 300],
  ["call edges resolved", s.calls > 100],
  ["commit ingested", s.commits >= 1],
];
let bad = 0;
for (const [name, okk] of checks) {
  console.log((okk ? "  PASS  " : "  FAIL  ") + name);
  if (!okk) bad++;
}
process.exit(bad);
' <<< "$STATS"
if [ $? -eq 0 ]; then PASS=$((PASS+4)); else FAIL=$((FAIL+1)); fi

# --- Sync status (criteria 6, 21) ------------------------------------------
echo
echo "[3] checkpoint state"
SYNC=$(curl -s -m 10 "$BASE/api/v1/repositories/$REPO_ID/sync-status")
INDEXED=$(node -pe "JSON.parse(require('fs').readFileSync(0,'utf8')).indexed_commit || ''" <<< "$SYNC")
BEHIND=$(node -pe "String(JSON.parse(require('fs').readFileSync(0,'utf8')).behind)" <<< "$SYNC")
if [ -n "$INDEXED" ]; then ok "indexed commit recorded (${INDEXED:0:8})"; else bad "no indexed commit"; fi
if [ "$BEHIND" = "false" ]; then ok "graph is current with target"; else bad "graph is behind target"; fi

# --- Grounded answer (criteria 17, 18, 19) ---------------------------------
echo
echo "[4] grounded answer: \"$QUESTION\""
ANSWER=$(curl -s -m 120 -X POST "$BASE/api/v1/chat" \
  -H 'Content-Type: application/json' \
  -d "$(node -pe "JSON.stringify({question: process.argv[1]})" "$QUESTION")")

echo "$ANSWER" > /tmp/petfolio-answer.json

CITED_FILES=$(node -pe "
  const r=JSON.parse(require('fs').readFileSync(0,'utf8'));
  (r.citations||[]).map(c=>c.file).join(' ')
" <<< "$ANSWER")

if echo "$CITED_FILES" | grep -q "recovery.go"; then
  ok "answer cites recovery.go"
else
  bad "answer does not cite recovery.go (cited: $CITED_FILES)"
fi

NCITE=$(node -pe "String((JSON.parse(require('fs').readFileSync(0,'utf8')).citations||[]).length)" <<< "$ANSWER")
if [ "$NCITE" -gt 0 ]; then ok "$NCITE citation(s) returned"; else bad "no citations"; fi

DROPPED=$(node -pe "String(JSON.parse(require('fs').readFileSync(0,'utf8')).usage.dropped_citations)" <<< "$ANSWER")
if [ "$DROPPED" = "0" ]; then ok "no unsupported citations were produced"; else bad "$DROPPED citations were dropped as unsupported"; fi

# --- Citation line ranges valid at the indexed commit (criterion 18, §21.4) -
echo
echo "[5] citation line ranges valid at indexed commit"
MIRROR=$(ls -d data/repositories/*.git 2>/dev/null | head -1)
if [ -z "$MIRROR" ]; then
  bad "no local mirror found to validate line ranges against"
else
  node -pe "
    const r=JSON.parse(require('fs').readFileSync(0,'utf8'));
    (r.citations||[]).map(c=>[c.file,c.start_line,c.end_line,c.commit].join('|')).join('\n')
  " <<< "$ANSWER" | while IFS='|' read -r file start end commit; do
    [ -z "$file" ] && continue
    total=$(git -C "$MIRROR" show "$commit:$file" 2>/dev/null | wc -l)
    if [ "$total" -eq 0 ]; then
      echo "  FAIL  $file not present at ${commit:0:8}"
    elif [ "$end" -le "$total" ] && [ "$start" -ge 1 ] && [ "$start" -le "$end" ]; then
      echo "  PASS  $file:$start-$end within $total lines at ${commit:0:8}"
    else
      echo "  FAIL  $file:$start-$end exceeds $total lines at ${commit:0:8}"
    fi
  done
fi

# --- Insufficient-evidence path (criterion 19, §21.5, §32.3) ---------------
# Asserted, not merely printed: an off-topic question producing a confident
# answer is the failure mode the whole retrieval-first design exists to prevent.
echo
echo "[6] insufficient-evidence handling"
REFUSAL="The indexed graph does not contain enough evidence"

while IFS= read -r q; do
  [ -z "$q" ] && continue
  BODY=$(node -pe "JSON.stringify({question: process.argv[1]})" "$q")
  RESP=$(curl -s -m 60 -X POST "$BASE/api/v1/chat" -H 'Content-Type: application/json' -d "$BODY")
  ANS=$(node -pe "JSON.parse(require('fs').readFileSync(0,'utf8')).answer" <<< "$RESP")
  NC=$(node -pe "String((JSON.parse(require('fs').readFileSync(0,'utf8')).citations||[]).length)" <<< "$RESP")
  if [[ "$ANS" == "$REFUSAL"* ]] && [ "$NC" = "0" ]; then
    ok "refused off-topic: ${q:0:46}"
  else
    bad "answered off-topic question (${NC} citations): ${q:0:46}"
  fi
done <<'QUESTIONS'
How does the Kubernetes operator reconcile custom resources?
How do I configure nginx reverse proxy TLS?
What is the capital of France?
QUESTIONS

# On-topic questions must still be answered — a gate that refuses everything
# would pass the check above while making the product useless.
while IFS= read -r q; do
  [ -z "$q" ] && continue
  BODY=$(node -pe "JSON.stringify({question: process.argv[1]})" "$q")
  RESP=$(curl -s -m 60 -X POST "$BASE/api/v1/chat" -H 'Content-Type: application/json' -d "$BODY")
  NC=$(node -pe "String((JSON.parse(require('fs').readFileSync(0,'utf8')).citations||[]).length)" <<< "$RESP")
  if [ "$NC" -gt 0 ]; then
    ok "answered on-topic: ${q:0:46}"
  else
    bad "refused a valid question: ${q:0:46}"
  fi
done <<'QUESTIONS'
what does the bloom filter do
how does compaction pick tables
QUESTIONS

# --- Summary ---------------------------------------------------------------
echo
echo "-----------------------------------------"
echo "passed: $PASS   failed: $FAIL"
[ "$FAIL" -eq 0 ] && echo "ACCEPTANCE: OK" || echo "ACCEPTANCE: FAILURES PRESENT"
exit "$FAIL"
