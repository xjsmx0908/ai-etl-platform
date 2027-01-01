import Link from "next/link";
import { useEffect, useState } from "react";
import { Badge } from "@/components/ui/Badge";
import { Button } from "@/components/ui/Button";
import { Card } from "@/components/ui/Card";
import { ConfirmDialog } from "@/components/ui/ConfirmDialog";
import { Input } from "@/components/ui/Input";
import { Select } from "@/components/ui/Select";
import { APIRequestError, apiClient, type KnowledgeRepairUpdate } from "@/lib/apiClient";
import { localizeFetchError } from "@/lib/fetchErrors";
import type { KnowledgeRepair, KnowledgeRepairAction, KnowledgeRepairOutcome, KnowledgeRepairStatus, ReleaseOverviewItem, ReleaseRequest } from "@/lib/types";
import { OriginalAnswerEvidence, RepairEvidence } from "./RepairEvidence";

export const STATUS_LABELS: Record<KnowledgeRepairStatus, string> = {
  open: "待排查",
  diagnosing: "排查中",
  diagnosed: "已排查",
  diagnosis_failed: "排查失败",
  verifying: "复验中",
  verified: "待确认答复",
  verification_failed: "复验未通过",
  closed: "已结案",
};

const ACTIONS: Record<KnowledgeRepairAction, { label: string; status: string; instructions: string; note: string }> = {
  no_change: {
    label: "维持原答复",
    status: "待说明结案",
    instructions: "资料和原答复一致，或原答复在现有资料范围内合理。依据充分时可以结案。",
    note: "记录支持原答复的资料或适用条件。",
  },
  not_determined: {
    label: "证据不足，未能确认",
    status: "待说明结案",
    instructions: "目前无法判定原答复是否正确，经人工确认后可记录这一结论。",
    note: "说明无法确认的原因和仍缺少的证据。",
  },
  awaiting_source: {
    label: "等待补充权威资料",
    status: "待补权威资料",
    instructions: "存在资料缺口或口径冲突时保留工单，收到可核对的资料后继续处理。",
    note: "记录缺少什么资料、向谁确认，以及何时跟进。",
  },
  retrieval: {
    label: "修正问答检索",
    status: "待修正检索",
    instructions: "权威资料已经发布，但问答未找到、错引或误解资料。记录处理动作，完成后复验原问题。",
    note: "记录需要调整的检索、引用或回答规则。",
  },
  publication: {
    label: "修订资料并跟进发布",
    status: "待修订或发布",
    instructions: "需要修订资料时，走知识发布审批。可关联已有申请，或先保存处置，创建申请后再关联。",
    note: "记录修订范围或关联此发版申请的原因。",
  },
};

const CLOSE_OUTCOMES: Record<KnowledgeRepairOutcome, { closed: string; submit: string; note: string }> = {
  no_change: { closed: "维持原答复并结案", submit: "维持答复并结案", note: "说明复核依据和适用范围。" },
  not_determined: { closed: "证据不足，未能确认", submit: "按证据不足结案", note: "说明无法确认的原因和可补充的线索。" },
  corrected: { closed: "已修正并结案", submit: "确认答复并结案", note: "说明修正内容和复验结论。" },
};

const REQUEST_LABELS: Record<ReleaseRequest["state"], string> = {
  approval_pending: "待审批",
  manual_exception: "等待人工处理",
  needs_info: "待补齐发布信息",
  rejected: "已拒绝，需更换申请",
  published: "已发布",
};

export const textAreaClass = "mt-1 block w-full rounded-lg border border-slate-300 bg-white px-3 py-2 text-sm font-normal focus:border-blue-500 focus:outline-none focus:ring-1 focus:ring-blue-500";

export function repairStatusLabel(item: KnowledgeRepair) {
  const { status, triage } = item;
  if (status === "open" || status === "diagnosed" || status === "diagnosis_failed") {
    if (triage) return ACTIONS[triage.action].status;
    if (status === "diagnosed") return "待人工研判";
  }
  return STATUS_LABELS[status];
}

function releaseHref(requestId: string, documentId?: string) {
  const params = new URLSearchParams({ request: requestId });
  if (documentId) params.set("document", documentId);
  return `/release-center?${params}`;
}

export function RepairDetail({ item, spaceName, busy, revision, setBusy, onUpdate }: {
  item: KnowledgeRepair;
  spaceName: string;
  busy: string;
  revision: number;
  setBusy: (operation: string) => void;
  onUpdate: (item: KnowledgeRepair) => void;
}) {
  const [error, setError] = useState("");
  const [repeatVerification, setRepeatVerification] = useState(false);
  const [publication, setPublication] = useState<{ request: ReleaseRequest | null; error?: string } | null>(null);
  const { status, triage, feedback_origin: feedback, resolution } = item;
  const closed = status === "closed";
  const running = status === "diagnosing" || status === "verifying";
  const canDiagnose = ["open", "diagnosis_failed", "diagnosed", "verification_failed"].includes(status);
  const missingReporter = !!feedback && !feedback.answer_id;
  const canMaintainAnswer = !feedback || feedback.original_reviewable === true;
  const canVerify = triage?.action === "retrieval" || triage?.action === "publication";
  const closeOutcome: KnowledgeRepairOutcome | undefined =
    triage?.action === "not_determined" || (triage?.action === "no_change" && canMaintainAnswer) ? triage.action :
    canVerify && status === "verified" && item.verification?.id ? "corrected" : undefined;
  const requestId = triage?.release_request_id;

  useEffect(() => {
    setPublication(null);
    if (!requestId) return;
    let active = true;
    apiClient.getReleaseRequest(requestId).then(({ request }) => {
      if (active) setPublication({ request });
    }).catch((err: Error) => {
      if (active) setPublication({ request: null, error: localizeFetchError(err.message) });
    });
    return () => { active = false; };
  }, [requestId, revision]);

  async function run(...update: KnowledgeRepairUpdate) {
    setBusy(update[0]);
    setError("");
    try {
      onUpdate(await apiClient.updateKnowledgeRepair(item.id, ...update));
      setRepeatVerification(false);
    } catch (err) {
      setError(err instanceof APIRequestError && err.status === 409
        ? "工单、发布版本或权限已变化，刷新后再继续处理。"
        : localizeFetchError((err as Error).message));
    } finally {
      setBusy("");
    }
  }

  return (
    <Card>
      <div className="space-y-5">
        <div className="flex flex-wrap items-start justify-between gap-3">
          <div className="min-w-0">
            <p className="text-xs text-slate-500">{spaceName} · {feedback ? "用户反馈" : "管理员建单"}</p>
            <h2 className="mt-1 break-words text-lg font-semibold text-slate-900">{item.question}</h2>
          </div>
          <Badge tone={closed ? "success" : "info"}>{repairStatusLabel(item)}</Badge>
        </div>
        {feedback && <p className="whitespace-pre-wrap break-words text-sm text-slate-700"><strong className="font-medium">用户疑点 </strong>{feedback.issue || "未提供可查看的疑点说明。"}</p>}
        {item.applicable_scope && <p className="break-words text-sm text-slate-600"><strong className="font-medium">原问答适用范围 </strong>{item.applicable_scope}</p>}
        {item.expected_answer && <p className="whitespace-pre-wrap break-words text-sm text-slate-600"><strong className="font-medium">预期答复 </strong>{item.expected_answer}</p>}
        {item.error && <p role="status" className="rounded-lg bg-amber-50 px-3 py-2 text-sm text-amber-900">{item.error}</p>}
        {error && <p role="alert" className="rounded-lg bg-red-50 px-3 py-2 text-sm text-red-700">{error}</p>}
        {status === "diagnosing" && <p role="status" className="text-sm text-blue-700">Agent 正在查找资料并核对相关发布版本。</p>}
        {status === "verifying" && <p role="status" className="text-sm text-blue-700">正在复跑原问题并核对引用。</p>}
        {missingReporter && <p role="status" className="rounded-lg bg-amber-50 px-3 py-2 text-sm text-amber-900">这条历史工单没有可用于复验的反馈账号记录。</p>}

        {feedback && <OriginalAnswerEvidence original={feedback.original} />}
        <RepairEvidence title={feedback ? "后续 Agent 排查" : "Agent 排查"} diagnosis={item.diagnosis} evidence={item.evidence} />
        {feedback && <RepairEvidence title="问答反馈取证" diagnosis={feedback.diagnosis} evidence={feedback.evidence} />}
        {canDiagnose && (
          <Button variant="secondary" size="sm" loading={busy === "diagnose"} disabled={!!busy} onClick={() => void run("diagnose")}>
            {item.diagnosis || feedback || status === "diagnosis_failed" ? "重新排查" : "启动 Agent 排查"}
          </Button>
        )}

        {resolution && (
          <section className="space-y-2 rounded-lg bg-slate-50 p-3">
            <h3 className="text-sm font-semibold text-slate-900">{CLOSE_OUTCOMES[resolution.outcome].closed}</h3>
            <p className="whitespace-pre-wrap break-words text-sm text-slate-800">{resolution.reason}</p>
          </section>
        )}
        {triage && (
          <section className="space-y-2 border-t border-slate-100 pt-4">
            <h3 className="text-sm font-semibold text-slate-900">已保存的处置</h3>
            <Badge tone="info">{ACTIONS[triage.action].label}</Badge>
            <p className="whitespace-pre-wrap break-words text-sm text-slate-700">{triage.note}</p>
          </section>
        )}
        {!closed && (
          <TriageForm key={triage?.id || "new"} item={item} busy={busy} disabled={running} canMaintainAnswer={canMaintainAnswer} revision={revision} onSave={(params) => void run("triage", params)} />
        )}
        {triage?.action === "publication" && (
          <PublicationStatus
            requestId={requestId}
            publication={publication}
          />
        )}
        {!closed && !running && triage && (triage.action === "retrieval" ||
          (triage.action === "publication" && requestId && publication?.request?.request_id === requestId && publication.request.state === "published")) &&
          !missingReporter && (status !== "verified" || repeatVerification) && (
          <VerifyForm key={triage.id} item={item} busy={busy} onVerify={(params) => void run("verify", { triage_id: triage.id, ...params })} />
        )}
        {item.verification && <VerificationResult item={item} />}
        {!closed && !running && triage && closeOutcome && (
          <CloseForm
            key={`${triage.id}/${item.verification?.id || ""}`}
            outcome={closeOutcome}
            fromFeedback={!!feedback}
            busy={busy}
            onClose={(reason) => void run("close", { triage_id: triage.id, verification_id: closeOutcome === "corrected" ? item.verification?.id : undefined, reason })}
            onRepeat={repeatVerification ? undefined : () => setRepeatVerification(true)}
          />
        )}
      </div>
    </Card>
  );
}

function TriageForm({ item, busy, disabled, canMaintainAnswer, revision, onSave }: {
  item: KnowledgeRepair;
  busy: string;
  disabled: boolean;
  canMaintainAnswer: boolean;
  revision: number;
  onSave: (params: { case_updated_at: string; action: KnowledgeRepairAction; note: string; release_request_id?: string }) => void;
}) {
  const [selected, setAction] = useState<KnowledgeRepairAction | "">(item.triage?.action || "");
  const action = selected === "no_change" && !canMaintainAnswer ? "" : selected;
  const [note, setNote] = useState(item.triage?.note || "");
  const [requestId, setRequestId] = useState(item.triage?.release_request_id || "");
  const currentAction = action ? ACTIONS[action] : null;
  const releaseRequestId = action === "publication" && requestId ? requestId : undefined;
  const hasChanges = !item.triage || action !== item.triage.action ||
    note.trim() !== item.triage.note || releaseRequestId !== item.triage.release_request_id;

  return (
    <form className="space-y-3 border-t border-slate-100 pt-4" onSubmit={(event) => {
      event.preventDefault();
      if (!action) return;
      onSave({ case_updated_at: item.updated_at, action, note: note.trim(), release_request_id: releaseRequestId });
    }}>
      <h3 className="text-sm font-semibold text-slate-900">{item.triage ? "调整处置" : "选择处置"}</h3>
      <label className="block text-sm font-medium text-slate-700">
        处置方式
        <Select required className="mt-1 block w-full" value={action} disabled={disabled || !!busy} onChange={(event) => setAction(event.target.value as KnowledgeRepairAction)}>
          <option value="">选择处理方式</option>
          {Object.entries(ACTIONS).filter(([value]) => canMaintainAnswer || value !== "no_change").map(([value, option]) => <option key={value} value={value}>{option.label}</option>)}
        </Select>
      </label>
      {currentAction && <p className="text-sm text-slate-600">{currentAction.instructions}</p>}
      {action === "publication" && <ReleaseOptions spaceId={item.space_id} requestId={requestId} setRequestId={setRequestId} disabled={disabled || !!busy} revision={revision} />}
      {currentAction && (
        <label className="block text-sm font-medium text-slate-700">
          处置依据
          <textarea className={textAreaClass} required maxLength={1000} value={note} disabled={disabled || !!busy} rows={2} placeholder={currentAction.note} onChange={(event) => setNote(event.target.value)} />
        </label>
      )}
      {hasChanges && item.verification && <p className="text-sm text-amber-900">保存新的处置会清除之前的复验结果。</p>}
      <Button type="submit" variant="secondary" loading={busy === "triage"} disabled={disabled || !!busy || !hasChanges || !action || !note.trim()}>保存处置</Button>
    </form>
  );
}

function ReleaseOptions({ spaceId, requestId, setRequestId, disabled, revision }: {
  spaceId: string;
  requestId: string;
  setRequestId: (id: string) => void;
  disabled: boolean;
  revision: number;
}) {
  const [requests, setRequests] = useState<(ReleaseOverviewItem & { request_id: string })[]>([]);
  const [error, setError] = useState("");
  const [loading, setLoading] = useState(true);

  useEffect(() => {
    let active = true;
    setLoading(true);
    setError("");
    apiClient.listReleaseOverview().then(({ items }) => {
      if (active) setRequests(items.filter((release): release is ReleaseOverviewItem & { request_id: string } =>
        release.knowledge_space_id === spaceId && !!release.request_id && !!release.request_state && release.request_state !== "rejected"));
    }).catch((err: Error) => {
      if (active) setError(localizeFetchError(err.message));
    }).finally(() => {
      if (active) setLoading(false);
    });
    return () => { active = false; };
  }, [spaceId, revision]);

  return (
    <div className="space-y-2">
      <label className="block text-sm font-medium text-slate-700">
        关联同空间的发布申请
        <Select className="mt-1 block w-full" value={requestId} disabled={disabled || loading} onChange={(event) => setRequestId(event.target.value)}>
          <option value="">暂未关联</option>
          {requestId && !requests.some((request) => request.request_id === requestId) && <option value={requestId}>已关联申请</option>}
          {requests.map((request) => (
            <option key={request.request_id} value={request.request_id}>
              {request.file_name || request.document_id} · {request.request_state ? REQUEST_LABELS[request.request_state] : "查看发布状态"}
            </option>
          ))}
        </Select>
      </label>
      <Link href="/release-center" className="text-sm font-medium text-blue-700 hover:underline">打开知识发布中心</Link>
      {error && <p role="alert" className="text-sm text-red-700">{error}</p>}
      {!loading && !error && !requests.length && <p className="text-sm text-slate-600">当前没有可关联的发布申请，可先保存处置。</p>}
    </div>
  );
}

function PublicationStatus({ requestId, publication }: {
  requestId?: string;
  publication: { request: ReleaseRequest | null; error?: string } | null;
}) {
  const { request, error } = publication || {};

  return (
    <section className="space-y-2 border-t border-slate-100 pt-4">
      <h3 className="text-sm font-semibold text-slate-900">关联发布</h3>
      {requestId ? (
        <>
          <Link href={releaseHref(requestId, request?.document_id)} className="text-sm font-medium text-blue-700 hover:underline">查看关联发布申请</Link>
          <p role="status" className="text-sm text-slate-600">{!publication ? "正在读取发布状态。" : request ? REQUEST_LABELS[request.state] : "发布状态暂不可用。"}</p>
          {request && request.state !== "published" && <p className="text-sm text-slate-600">申请发布后，刷新工单再复验原问题。</p>}
          {error && <p role="alert" className="text-sm text-red-700">{error}</p>}
        </>
      ) : <p className="text-sm text-slate-600">保存发布申请后，才能跟进审批和复验。</p>}
    </section>
  );
}

function VerifyForm({ item, busy, onVerify }: {
  item: KnowledgeRepair;
  busy: string;
  onVerify: (params: { username?: string; expected_answer: string }) => void;
}) {
  const [username, setUsername] = useState(item.verification?.username || "");
  const [expectedAnswer, setExpectedAnswer] = useState(item.expected_answer || "");
  const fromFeedback = !!item.feedback_origin;
  return (
    <form className="space-y-3 border-t border-slate-100 pt-4" onSubmit={(event) => {
      event.preventDefault();
      onVerify({ username: fromFeedback ? undefined : username.trim(), expected_answer: expectedAnswer.trim() });
    }}>
      <h3 className="text-sm font-semibold text-slate-900">复验原问题</h3>
      {fromFeedback ? <p className="text-sm text-slate-600">按反馈者的权限和原问答范围复跑。</p> : (
        <label className="block text-sm font-medium text-slate-700">
          复验账号用户名（有该空间访问权限的非管理员）
          <Input className="mt-1 block" required maxLength={128} value={username} onChange={(event) => setUsername(event.target.value)} />
        </label>
      )}
      <label className="block text-sm font-medium text-slate-700">
        预期答复
        <textarea className={textAreaClass} rows={2} required maxLength={2000} value={expectedAnswer} onChange={(event) => setExpectedAnswer(event.target.value)} />
      </label>
      <Button type="submit" loading={busy === "verify"} disabled={!!busy || (!fromFeedback && !username.trim()) || !expectedAnswer.trim()}>复验原问题</Button>
    </form>
  );
}

function CloseForm({ outcome, fromFeedback, busy, onClose, onRepeat }: {
  outcome: KnowledgeRepairOutcome;
  fromFeedback: boolean;
  busy: string;
  onClose: (reason: string) => void;
  onRepeat?: () => void;
}) {
  const [reason, setReason] = useState("");
  const [confirm, setConfirm] = useState(false);
  const labels = CLOSE_OUTCOMES[outcome];
  return (
    <section className="border-t border-slate-100 pt-4">
      <form className="space-y-3" onSubmit={(event) => {
        event.preventDefault();
        if (reason.trim()) setConfirm(true);
      }}>
        <h3 className="text-sm font-semibold text-slate-900">结案</h3>
        {outcome === "corrected" && <p className="text-sm text-slate-600">对照预期答复，确认复验内容正确且引用能够支撑它。</p>}
        <label className="block text-sm font-medium text-slate-700">
          {fromFeedback ? "回传给反馈者的结论" : "结案说明"}
          <textarea className={textAreaClass} required rows={2} maxLength={1000} value={reason}
            placeholder={labels.note}
            onChange={(event) => setReason(event.target.value)} />
        </label>
        {fromFeedback && <p className="text-sm text-slate-600">请使用反馈者可见的资料和信息。</p>}
        <div className="flex flex-wrap gap-2">
          <Button type="submit" disabled={!!busy || !reason.trim()}>{labels.submit}</Button>
          {outcome === "corrected" && onRepeat && <Button type="button" variant="secondary" disabled={!!busy} onClick={onRepeat}>重新复验</Button>}
        </div>
      </form>
      <ConfirmDialog
        open={confirm}
        tone="primary"
        loading={busy === "close"}
        title="确认结案"
        message={fromFeedback ? "结案后，反馈者可在问答反馈记录查看此说明。" : "确认保存此结案说明。"}
        confirmLabel="确认结案"
        onConfirm={() => { setConfirm(false); onClose(reason.trim()); }}
        onCancel={() => setConfirm(false)}
      />
    </section>
  );
}

function VerificationResult({ item }: { item: KnowledgeRepair }) {
  const result = item.verification;
  if (!result) return null;
  const passed = item.status === "closed" || item.status === "verified";

  return (
    <section className="space-y-3 border-t border-slate-100 pt-4">
      <h3 className="text-sm font-semibold text-slate-900">复验结果</h3>
      <p className="text-sm text-slate-600">{item.feedback_origin ? "按反馈者权限复验" : `复验账号 ${result.username || "未记录"}`} · {new Date(result.verified_at).toLocaleString("zh-CN")}</p>
      {passed && <Badge tone="success">{result.release_request_id ? "已引用目标发布版本" : "已引用当前有效资料"}</Badge>}
      <p className="whitespace-pre-wrap break-words rounded-lg bg-slate-50 p-3 text-sm text-slate-800">{result.answer || "问答系统未返回答复。"}</p>
      {!!result.citations?.length && (
        <ul className="space-y-2">
          {result.citations.map((citation) => (
            <li key={`${citation.doc_id}/${citation.chunk_id}`}>
              <details className="rounded-lg border border-slate-200 px-3 py-2 text-sm">
                <summary className="cursor-pointer text-slate-800">
                  {citation.file_name || citation.doc_id}
                  {citation.doc_id === result.document_id && citation.document_version_id === result.document_version_id && citation.generation_id === result.generation_id && (
                    <Badge tone="success" className="ml-2">目标版本</Badge>
                  )}
                </summary>
                <div className="mt-2 space-y-2">
                  <p className="break-all text-xs text-slate-500">版本 {citation.document_version_id} · 索引代际 {citation.generation_id}</p>
                  <p className="whitespace-pre-wrap break-words text-slate-700">{citation.content}</p>
                  <Link href={`/documents/${encodeURIComponent(citation.doc_id)}`} className="font-medium text-blue-700 hover:underline">打开文档</Link>
                </div>
              </details>
            </li>
          ))}
        </ul>
      )}
    </section>
  );
}
