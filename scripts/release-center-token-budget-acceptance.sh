#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "${ROOT_DIR}"
export COMPOSE_PROJECT_NAME="${COMPOSE_PROJECT_NAME:-ai-etl-release-token-budget}"
case "${COMPOSE_PROJECT_NAME}" in
  ai-etl-release-token-budget|ai-etl-release-token-budget-*) ;;
  *) echo "[release-center-token-budget] expected an ai-etl-release-token-budget project" >&2; exit 1 ;;
esac
export COMPOSE_DISABLE_ENV_FILE=1
export COMPOSE_PATH_SEPARATOR=':'
export COMPOSE_PROFILES=''
export COMPOSE_FILE="docker-compose.yml:docker-compose.eval.yml:docker-compose.smoke.yml:docker-compose.governance.yml"
export API_PORT="${API_PORT:-8085}"
export QUERY_API_HOST_PORT="${API_PORT}"
export WEB_PORT="${WEB_PORT:-3105}"
export ENVIRONMENT=staging
export JWT_SECRET="${JWT_SECRET:-release-token-budget-jwt-secret-2026}"
export BOOTSTRAP_ADMIN_TENANT="${BOOTSTRAP_ADMIN_TENANT:-release-token-budget-tenant}"
export BOOTSTRAP_ADMIN_USERNAME="${BOOTSTRAP_ADMIN_USERNAME:-release-token-budget-admin}"
export BOOTSTRAP_ADMIN_PASSWORD="${BOOTSTRAP_ADMIN_PASSWORD:-release-token-budget-password-2026}"
export EMBED_DIMENSION="${EMBED_DIMENSION:-768}"
export STORE_COLLECTION="${STORE_COLLECTION:-release-token-budget-documents}"
export AGENT_PLANNER_TYPE="llm"
export AGENT_REVIEW_MAX_TOKEN_BUDGET="${AGENT_REVIEW_MAX_TOKEN_BUDGET:-64}"
export LLM_ENDPOINT="${LLM_ENDPOINT:-http://host.docker.internal:11434/v1/chat/completions}"
export LLM_MODEL="${LLM_MODEL:-qwen2.5:1.5b}"
export EMBED_ENDPOINT="${EMBED_ENDPOINT:-http://host.docker.internal:11434/api/embeddings}"
export EMBED_MODEL="${EMBED_MODEL:-nomic-embed-text}"
export GOVERNANCE_REPORT_DIR="${GOVERNANCE_REPORT_DIR:-${ROOT_DIR}/artifacts/release-center-token-budget-acceptance}"
REPORT_PATH="${GOVERNANCE_REPORT_DIR}/release-center-token-budget-$(date -u +%Y%m%dT%H%M%SZ).json"

case "${LLM_ENDPOINT,,} ${LLM_MODEL,,}" in
  *mock*|*localhost:18080*|*127.0.0.1:18080*)
    echo "LLM_ENDPOINT/LLM_MODEL must point to a real model" >&2
    exit 2
    ;;
esac

cleanup() {
  local code=$?
  if [[ "${RELEASE_TOKEN_BUDGET_KEEP_SERVICES:-0}" != "1" ]]; then
    docker compose down -v --remove-orphans >/dev/null 2>&1 || true
  fi
  exit "${code}"
}
trap cleanup EXIT

docker compose up -d --build --quiet-pull query-api etl-worker
for _ in $(seq 1 90); do
  curl -fsS "http://127.0.0.1:${API_PORT}/healthz" >/dev/null && break
  sleep 2
done
curl -fsS "http://127.0.0.1:${API_PORT}/healthz" >/dev/null
python3 scripts/release-center-token-budget-acceptance.py \
  --api-url "http://127.0.0.1:${API_PORT}" \
  --report "${REPORT_PATH}" \
  --timeout "${MAX_WAIT_SECONDS:-300}"
echo "[release-center-token-budget] retained report: ${REPORT_PATH}"
