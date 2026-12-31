import type {
  AgentApproval,
  AgentRun,
  AnswerFeedback,
  AnswerFeedbackHistory,
  AnswerMeta,
  AuditListResponse,
  Document,
  DocumentChunksResponse,
  DocumentSearchResult,
  DocumentsResponse,
  Health,
  LoginResponse,
  KnowledgeRepair,
  KnowledgeRepairAction,
  KnowledgeRepairStatusFilter,
  KnowledgeSpace,
  ReleaseRequestsResponse,
  ReleaseRequestDetail,
  ReleaseReview,
  ReleaseOverviewResponse,
  Source,
  TaskStatus,
  UploadResult,
  User,
} from "./types";
import { clearUser, setUser } from "./auth";
import { consumeQuerySSEStream } from "./querySSE";

// Every call goes through /api/* (same-origin) so the HttpOnly `ai_etl_token`
// cookie is sent automatically by the browser. The Next.js route handlers
// turn that cookie into `Authorization: Bearer <token>` on the upstream call.

const BASE = "/api";

type RequestOptions = RequestInit & { redirectOn401?: boolean };

export class APIRequestError extends Error {
  constructor(message: string, readonly status: number) {
    super(message);
  }
}

async function request<T>(path: string, init: RequestOptions = {}): Promise<T> {
  const { redirectOn401 = true, ...fetchInit } = init;
  const isFormData = typeof FormData !== "undefined" && fetchInit.body instanceof FormData;
  const resp = await fetch(`${BASE}${path}`, {
    ...fetchInit,
    headers: {
      ...(fetchInit.body && !isFormData ? { "Content-Type": "application/json" } : {}),
      ...(fetchInit.headers || {}),
    },
  });

  if (resp.status === 204) return undefined as T;

  const text = await resp.text();
  let data: unknown = null;
  try {
    data = text ? JSON.parse(text) : null;
  } catch {
    data = text;
  }

  if (!resp.ok) {
    const errorCode =
      data && typeof data === "object" && typeof (data as { error?: unknown }).error === "string"
        ? (data as { error: string }).error
        : "";
    const reauthenticationAction =
      data && typeof data === "object" && typeof (data as { action?: unknown }).action === "string"
        ? (data as { action: string }).action
        : "";
    const message =
      data && typeof data === "object" && typeof (data as { error?: unknown }).error === "string"
        ? ((data as { error: string }).error as string)
        : `请求失败: ${resp.status}`;
    if (
      resp.status === 401 &&
      errorCode === "reauthentication_required" &&
      reauthenticationAction &&
      typeof window !== "undefined"
    ) {
      const returnTo = `${window.location.pathname}${window.location.search}`;
      const start = await fetch("/api/auth/reauth/start", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ action: reauthenticationAction, return_to: returnTo }),
      });
      const startData = (await start.json().catch(() => null)) as { authorization_url?: unknown } | null;
      if (start.ok && typeof startData?.authorization_url === "string") {
        window.location.assign(startData.authorization_url);
        throw new Error("reauthentication_required");
      }
      throw new Error("reauthentication_unavailable");
    }
    if (resp.status === 401 && redirectOn401) {
      clearUser();
      if (typeof window !== "undefined") window.location.replace("/login");
    }
    throw new APIRequestError(message, resp.status);
  }
  return data as T;
}

// ── Auth ─────────────────────────────────────────────────────────────────

export async function login(username: string, password: string): Promise<User> {
  const resp = await request<LoginResponse>("/auth/login", {
    method: "POST",
    body: JSON.stringify({ username, password }),
    redirectOn401: false,
  });
  setUser(resp.user);
  return resp.user;
}

export async function demoLogin(account: "user" | "admin"): Promise<User> {
  const resp = await request<LoginResponse>("/auth/demo-login", {
    method: "POST",
    body: JSON.stringify({ account }),
    redirectOn401: false,
  });
  setUser(resp.user);
  return resp.user;
}

export async function currentSession(): Promise<User> {
  const resp = await request<{ user: User }>("/auth/session", { redirectOn401: false });
  setUser(resp.user);
  return resp.user;
}

export async function logout(): Promise<void> {
  await request<void>("/auth/logout", { method: "POST" });
  clearUser();
}

// ── Documents ────────────────────────────────────────────────────────────

export type ListDocumentsParams = {
  limit?: number;
  offset?: number;
  status?: string;
  permission?: string;
  q?: string;
};

export async function listDocuments(params: ListDocumentsParams = {}): Promise<DocumentsResponse> {
  const sp = new URLSearchParams();
  if (params.limit != null) sp.set("limit", String(params.limit));
  if (params.offset != null) sp.set("offset", String(params.offset));
  if (params.status) sp.set("status", params.status);
  if (params.permission) sp.set("permission", params.permission);
  if (params.q) sp.set("q", params.q);
  const qs = sp.toString();
  return request<DocumentsResponse>(`/documents${qs ? `?${qs}` : ""}`);
}

export async function getDocument(id: string): Promise<Document> {
  return request<Document>(`/documents/${encodeURIComponent(id)}`);
}

export async function getDocumentChunks(id: string): Promise<DocumentChunksResponse> {
  return request<DocumentChunksResponse>(`/documents/${encodeURIComponent(id)}/chunks`);
}

export async function searchDocuments(
  q: string,
  limit = 100
): Promise<{ total: number; items: DocumentSearchResult[] }> {
  const sp = new URLSearchParams({ q, limit: String(limit) });
  return request(`/documents/search?${sp.toString()}`);
}

export async function deleteDocument(id: string): Promise<{ job_id: string; status: "pending" | "processing" }> {
  return request(`/documents/${encodeURIComponent(id)}`, { method: "DELETE" });
}

export async function updateDocumentPublication(id: string, publicationStatus: "draft" | "published" | "retired"): Promise<Document> {
  return request<Document>(`/documents/${encodeURIComponent(id)}`, {
    method: "PATCH",
    body: JSON.stringify({ publication_status: publicationStatus }),
  });
}

export async function updateDocumentGovernance(id: string, params: { owner: string; effective_date: string; doc_status: "active" | "superseded" | "archived"; supersedes?: string }): Promise<Document> {
  return request<Document>(`/documents/${encodeURIComponent(id)}`, {
    method: "PATCH",
    body: JSON.stringify(params),
  });
}

export async function listKnowledgeSpaces(): Promise<{ items: KnowledgeSpace[] }> {
  return request<{ items: KnowledgeSpace[] }>("/knowledge-spaces");
}

export async function createKnowledgeSpace(params: { id: string; name: string; kind?: "production" | "demo"; purpose?: string }): Promise<KnowledgeSpace> {
  return request<KnowledgeSpace>("/knowledge-spaces", {
    method: "POST",
    body: JSON.stringify({ id: params.id, name: params.name, kind: params.kind || "production", purpose: params.purpose || "" }),
  });
}

export async function updateKnowledgeSpace(id: string, params: { purpose: string }): Promise<KnowledgeSpace> {
  return request<KnowledgeSpace>(`/knowledge-spaces/${encodeURIComponent(id)}`, {
    method: "PATCH",
    body: JSON.stringify({ purpose: params.purpose }),
  });
}

// ── Upload / Task ────────────────────────────────────────────────────────

// Passing docId replaces that document with a new version (the caller must own
// it, or be an admin). Omitting it creates a new document, and identical content
// is recognised as a duplicate instead of being ingested twice.
export async function uploadDocument(
  file: File,
  permission: string,
  docId?: string,
  knowledgeSpaceId?: string,
  governance?: { docStatus?: "active" | "superseded" | "archived"; owner?: string; effectiveDate?: string; supersedes?: string }
): Promise<UploadResult> {
  const maxUploadSizeMB = 100;
  if (file.size > maxUploadSizeMB * 1024 * 1024) {
    throw new Error(`文件过大，单个文件最大允许 ${maxUploadSizeMB} MB`);
  }
  const fd = new FormData();
  fd.append("file", file);
  fd.append("permission", permission);
  if (docId?.trim()) fd.append("doc_id", docId.trim());
  if (knowledgeSpaceId?.trim()) fd.append("knowledge_space_id", knowledgeSpaceId.trim());
  if (governance?.docStatus) fd.append("doc_status", governance.docStatus);
  if (governance?.owner?.trim()) fd.append("owner", governance.owner.trim());
  if (governance?.effectiveDate?.trim()) fd.append("effective_date", governance.effectiveDate.trim());
  if (governance?.supersedes?.trim()) fd.append("supersedes", governance.supersedes.trim());
  return request<UploadResult>("/upload", { method: "POST", body: fd });
}

export async function getTaskStatus(docId: string): Promise<TaskStatus> {
  return request<TaskStatus>(`/tasks/${encodeURIComponent(docId)}`);
}

export async function cancelTask(docId: string): Promise<TaskStatus> {
  return request<TaskStatus>(`/tasks/${encodeURIComponent(docId)}/cancel`, { method: "POST" });
}

// ── Users (admin only) ───────────────────────────────────────────────────

export type CreateUserParams = {
  username: string;
  password: string;
  role: string;
  tenant_id: string;
  active?: boolean;
};

export type UpdateUserParams = {
  role?: string;
  tenant_id?: string;
  active?: boolean;
};

export async function listUsers(params: { limit?: number; offset?: number } = {}): Promise<{ items: User[]; total: number }> {
  const sp = new URLSearchParams();
  if (params.limit != null) sp.set("limit", String(params.limit));
  if (params.offset != null) sp.set("offset", String(params.offset));
  const qs = sp.toString();
  return request<{ items: User[]; total: number }>(`/users${qs ? `?${qs}` : ""}`);
}

export async function createUser(params: CreateUserParams): Promise<User> {
  return request<User>("/users", { method: "POST", body: JSON.stringify(params) });
}

export async function updateUser(id: string, params: UpdateUserParams): Promise<User> {
  return request<User>(`/users/${encodeURIComponent(id)}`, {
    method: "PUT",
    body: JSON.stringify(params),
  });
}

export async function deleteUser(id: string): Promise<void> {
  return request<void>(`/users/${encodeURIComponent(id)}`, { method: "DELETE" });
}

export async function setUserPassword(id: string, password: string): Promise<void> {
  return request<void>(`/users/${encodeURIComponent(id)}/password`, {
    method: "POST",
    body: JSON.stringify({ password }),
  });
}

// ── Audit (admin only) ───────────────────────────────────────────────────

export type ListAuditParams = {
  limit?: number;
  offset?: number;
  action?: string;
  q?: string;
};

export async function listAudit(params: ListAuditParams = {}): Promise<AuditListResponse> {
  const sp = new URLSearchParams();
  if (params.limit != null) sp.set("limit", String(params.limit));
  if (params.offset != null) sp.set("offset", String(params.offset));
  if (params.action) sp.set("action", params.action);
  if (params.q) sp.set("q", params.q);
  const qs = sp.toString();
  return request<AuditListResponse>(`/audit${qs ? `?${qs}` : ""}`);
}

// ── System / Agent / Query ───────────────────────────────────────────────

export async function getHealth(): Promise<Health> {
  return request<Health>("/system/health");
}

export async function createAgentRun(task: string): Promise<AgentRun> {
  return request<AgentRun>("/agent/runs", {
    method: "POST",
    body: JSON.stringify({ task, auto_execute: true }),
  });
}

export async function createDocumentPublicationRun(documentId: string): Promise<AgentRun> {
  return request<AgentRun>("/agent/runs", {
    method: "POST",
    body: JSON.stringify({ workflow: "document_publication", document_id: documentId }),
  });
}

export async function listReleaseRequests(): Promise<ReleaseRequestsResponse> {
  return request<ReleaseRequestsResponse>("/release-center/requests");
}
export async function listReleaseOverview(): Promise<ReleaseOverviewResponse> {
  return request<ReleaseOverviewResponse>("/release-center/overview");
}
export async function getReleaseRequest(id: string): Promise<ReleaseRequestDetail> {
	return request<ReleaseRequestDetail>(`/release-center/requests/${encodeURIComponent(id)}`);
}
export async function getReleaseReview(id: string): Promise<{ review: ReleaseReview }> {
	return request<{ review: ReleaseReview }>(`/release-center/review-reports/${encodeURIComponent(id)}`);
}
export async function decideReleaseRequest(id: string, decision: "approved" | "rejected", reason = ""): Promise<ReleaseRequestDetail> {
  return request<ReleaseRequestDetail>(`/release-center/requests/${encodeURIComponent(id)}`, { method: "POST", body: JSON.stringify({ decision, reason }) });
}

export function listKnowledgeRepairs(
  filters: { space_id?: string; status?: KnowledgeRepairStatusFilter; offset?: number },
  signal?: AbortSignal,
): Promise<KnowledgeRepair[]> {
  const params = new URLSearchParams();
  if (filters.space_id) params.set("space_id", filters.space_id);
  if (filters.status) params.set("status", filters.status);
  if (filters.offset) params.set("offset", String(filters.offset));
  return request(`/knowledge-repairs?${params}`, { signal });
}

export function getKnowledgeRepair(id: string, signal?: AbortSignal): Promise<KnowledgeRepair> {
  return request(`/knowledge-repairs/${encodeURIComponent(id)}`, { signal });
}

export function createKnowledgeRepair(params: { space_id: string; question: string; expected_answer?: string }): Promise<KnowledgeRepair> {
  return request("/knowledge-repairs", { method: "POST", body: JSON.stringify(params) });
}

export type KnowledgeRepairUpdate =
  | ["diagnose"]
  | ["triage", { case_updated_at: string; action: KnowledgeRepairAction; note: string; release_request_id?: string }]
  | ["verify", { triage_id: string; username?: string; expected_answer: string }]
  | ["close", { triage_id: string; verification_id?: string; reason: string }];

export function updateKnowledgeRepair(id: string, ...[action, params]: KnowledgeRepairUpdate): Promise<KnowledgeRepair> {
  return request(`/knowledge-repairs/${encodeURIComponent(id)}/${action}`, {
    method: "POST",
    body: JSON.stringify(params ?? {}),
  });
}

export function submitAnswerFeedback(id: string, note: string): Promise<AnswerFeedback> {
  return request(`/qa-feedback/${encodeURIComponent(id)}`, { method: "POST", body: JSON.stringify({ note }) });
}

export function getAnswerFeedback(id: string, signal?: AbortSignal): Promise<AnswerFeedback> {
  return request(`/qa-feedback/${encodeURIComponent(id)}`, { signal });
}

export function listAnswerFeedback(before?: string, signal?: AbortSignal): Promise<AnswerFeedbackHistory> {
  const suffix = before ? `?before=${encodeURIComponent(before)}` : "";
  return request(`/qa-feedback${suffix}`, { signal });
}

export async function getAgentRun(id: string): Promise<AgentRun> {
  return request<AgentRun>(`/agent/runs/${encodeURIComponent(id)}`);
}

export async function listAgentApprovals(id: string): Promise<AgentApproval[]> {
  return request<AgentApproval[]>(`/agent/runs/${encodeURIComponent(id)}/approvals`);
}

export async function approveAgentRun(id: string, reason: string): Promise<AgentRun> {
  return request<AgentRun>(`/agent/runs/${encodeURIComponent(id)}/approve`, {
    method: "POST",
    body: JSON.stringify({ reason }),
  });
}

export async function rejectAgentRun(id: string, reason: string): Promise<AgentRun> {
  return request<AgentRun>(`/agent/runs/${encodeURIComponent(id)}/reject`, {
    method: "POST",
    body: JSON.stringify({ reason }),
  });
}

export async function resumeAgentRun(id: string): Promise<AgentRun> {
  return request<AgentRun>(`/agent/runs/${encodeURIComponent(id)}/resume`, { method: "POST", body: "{}" });
}

export async function cancelAgentRun(id: string, reason: string): Promise<AgentRun> {
  return request<AgentRun>(`/agent/runs/${encodeURIComponent(id)}/cancel`, {
    method: "POST",
    body: JSON.stringify({ reason }),
  });
}

export type QuerySSEHandlers = {
  onStatus?: (progress: { stage: string; message: string; state: string }) => void;
  onSources?: (sources: Source[]) => void;
  onDelta?: (text: string) => void;
  onReplace?: (text: string) => void;
  onDone?: (meta: AnswerMeta) => void;
  onError?: (message: string) => void;
};

export async function querySSE(
  question: string,
  handlers: QuerySSEHandlers,
  signal?: AbortSignal,
  filters?: { knowledge_space_id?: string; track_feedback?: boolean }
): Promise<void> {
  const resp = await fetch(`${BASE}/query`, {
    method: "POST",
    headers: { "Content-Type": "application/json", Accept: "text/event-stream" },
    body: JSON.stringify({ question, top_k: 5, ...filters }),
    signal,
  });

  if (resp.status === 401) {
    clearUser();
    if (typeof window !== "undefined") window.location.replace("/login");
    throw new Error("未登录或登录已过期");
  }
  if (!resp.ok) throw new Error(`请求失败: ${resp.status}`);
  if (!resp.body) throw new Error("服务无响应");

  await consumeQuerySSEStream(resp.body, handlers);
}

export const apiClient = {
  login,
  demoLogin,
  currentSession,
  logout,
  listDocuments,
  getDocument,
  getDocumentChunks,
  searchDocuments,
  deleteDocument,
	updateDocumentPublication,
	updateDocumentGovernance,
  listKnowledgeSpaces,
  createKnowledgeSpace,
  updateKnowledgeSpace,
  uploadDocument,
  getTaskStatus,
  cancelTask,
  listUsers,
  createUser,
  updateUser,
  deleteUser,
  setUserPassword,
  listAudit,
  getHealth,
  createAgentRun,
  createDocumentPublicationRun,
	listReleaseRequests,
	listReleaseOverview,
	getReleaseRequest,
	getReleaseReview,
	decideReleaseRequest,
  listKnowledgeRepairs,
  getKnowledgeRepair,
  createKnowledgeRepair,
  updateKnowledgeRepair,
  submitAnswerFeedback,
  getAnswerFeedback,
  listAnswerFeedback,
  getAgentRun,
  listAgentApprovals,
  approveAgentRun,
  rejectAgentRun,
  resumeAgentRun,
  cancelAgentRun,
  querySSE,
};
