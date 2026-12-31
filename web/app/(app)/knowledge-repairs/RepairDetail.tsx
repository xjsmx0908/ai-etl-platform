import Link from "next/link";
import { useCallback, useEffect, useState } from "react";
import { Badge } from "@/components/ui/Badge";
import { Button } from "@/components/ui/Button";
import { Card } from "@/components/ui/Card";
import { ConfirmDialog } from "@/components/ui/ConfirmDialog";
import { Input } from "@/components/ui/Input";
import { Select } from "@/components/ui/Select";
import { apiClient } from "@/lib/apiClient";
import { localizeFetchError } from "@/lib/fetchErrors";
import type { KnowledgeRepair, KnowledgeRepairStatus, KnowledgeRepairTool, ReleaseOverviewItem } from "@/lib/types";

export const STATUS_LABELS: Record<KnowledgeRepairStatus, string> = {
  open: "待排查",
  diagnosing: "排查中",
  diagnosed: "待修复或复验",
  diagnosis_failed: "排查失败",
  verifying: "复验中",
  verified: "待确认答复",
  verification_failed: "复验未通过",
  closed: "已关闭",
};

const DISPOSITIONS: Record<string, string> = {
  missing_authoritative_source: "未找到权威资料",
  awaiting_publication: "资料尚待发布",
  stale_reference: "引用与当前发布版本不符",
  knowledge_gap: "已发布资料内容不足",
  no_issue: "未发现异常",
  inconclusive: "证据不足",
};

const TOOLS: Record<KnowledgeRepairTool, string> = {
  search: "资料检索",
  document: "文档与发布版本",
  probe: "问答探针",
  feedback: "用户提交的回答核查",
};

export const textAreaClass = "mt-1 block w-full rounded-lg border border-slate-300 bg-white px-3 py-2 text-sm font-normal focus:border-blue-500 focus:outline-none focus:ring-1 focus:ring-blue-500";

export function RepairDetail({ item, spaceName, busy, setBusy, onUpdate }: {
  item: KnowledgeRepair;
  spaceName: string;
  busy: string;
  setBusy: (operation: string) => void;
  onUpdate: (item: KnowledgeRepair) => void;
}) {
  const [error, setError] = useState("");
  const [confirmationID, setConfirmationID] = useState("");
  const [repeatVerification, setRepeatVerification] = useState(false);
  const { status, diagnosis, verification } = item;
  const verificationID = verification?.id || verification?.verified_at || "";
  const fromFeedback = item.evidence?.some((evidence) => evidence.name === "feedback");
  const canDiagnose = ["open", "diagnosis_failed", "diagnosed", "verification_failed"].includes(status);
  const canVerify = ["diagnosed", "verification_failed", "verified"].includes(status);

  async function run(action: "diagnose" | "verify" | "close", params?: Parameters<typeof apiClient.updateKnowledgeRepair>[2]) {
    setBusy(action);
    setError("");
    try {
      onUpdate(await apiClient.updateKnowledgeRepair(item.id, action, params));
      setConfirmationID("");
      setRepeatVerification(false);
    } catch (err) {
      setError(localizeFetchError((err as Error).message));
      setConfirmationID("");
    } finally {
      setBusy("");
    }
  }

  return (
    <Card>
      <div className="space-y-5">
        <div className="flex flex-wrap items-start justify-between gap-3">
          <div className="min-w-0">
            <p className="text-xs text-slate-500">{spaceName}{fromFeedback && " · 用户反馈"}</p>
            <h2 className="mt-1 break-words text-lg font-semibold text-slate-900">{item.question}</h2>
          </div>
          <Badge tone={status === "closed" ? "success" : "info"}>{STATUS_LABELS[status]}</Badge>
        </div>
        {item.applicable_scope && <p className="break-words text-sm text-slate-600"><strong className="font-medium">原问答适用范围 </strong>{item.applicable_scope}</p>}
        {item.expected_answer && <p className="whitespace-pre-wrap break-words text-sm text-slate-600"><strong className="font-medium">预期答复 </strong>{item.expected_answer}</p>}
        {error && <p role="alert" className="rounded-lg bg-red-50 px-3 py-2 text-sm text-red-700">{error}</p>}
        {item.error && <p role="status" className="rounded-lg bg-amber-50 px-3 py-2 text-sm text-amber-900">{item.error}</p>}
        {status === "diagnosing" || busy === "diagnose" ? <p role="status" className="text-sm text-blue-700">Agent 正在查找资料、核对发布版本和问答引用。</p> : null}
        {status === "verifying" || busy === "verify" ? <p role="status" className="text-sm text-blue-700">正在复跑原问题并核对发布版本。</p> : null}
        {canDiagnose && (
          <Button variant={diagnosis ? "secondary" : "primary"} loading={busy === "diagnose"} disabled={!!busy} onClick={() => void run("diagnose")}>
            {diagnosis || status === "diagnosis_failed" ? "重新排查" : "启动 Agent 排查"}
          </Button>
        )}
        {diagnosis && (
          <section className="space-y-3 border-t border-slate-100 pt-4">
            <div className="flex flex-wrap items-center gap-2">
              <h3 className="text-sm font-semibold text-slate-900">排查结论</h3>
              <Badge tone="brand">{DISPOSITIONS[diagnosis.disposition] || "待人工复核"}</Badge>
            </div>
            <p className="whitespace-pre-wrap break-words text-sm text-slate-700">{diagnosis.summary}</p>
            <div className="rounded-lg bg-blue-50 px-3 py-2 text-sm text-slate-800">
              <p className="font-medium">处理建议</p>
              <p className="mt-1 whitespace-pre-wrap break-words">{diagnosis.recommendation}</p>
            </div>
          </section>
        )}
        {!!item.evidence?.length && (
          <section className="space-y-2 border-t border-slate-100 pt-4">
            <h3 className="text-sm font-semibold text-slate-900">排查证据</h3>
            {item.evidence.map((evidence) => (
              <details key={evidence.id} className="rounded-lg border border-slate-200 px-3 py-2 text-sm">
                <summary className="cursor-pointer text-slate-800">
                  {TOOLS[evidence.name]} · {evidence.id}
                  {diagnosis?.evidence_ids?.includes(evidence.id) && <Badge className="ml-2" tone="info">结论引用</Badge>}
                </summary>
                <pre className="mt-2 max-h-72 overflow-y-auto whitespace-pre-wrap break-words rounded bg-slate-50 p-2 text-xs text-slate-700">{JSON.stringify(evidence.data, null, 2)}</pre>
              </details>
            ))}
          </section>
        )}
        {canVerify && (status !== "verified" || repeatVerification) && (
          <VerifyForm item={item} busy={busy} onVerify={(params) => void run("verify", params)} />
        )}
        {verification && <VerificationResult item={item} />}
        {status === "verified" && (
          <div className="space-y-3 border-t border-slate-100 pt-4">
            <p className="text-sm text-slate-600">请逐条对照预期答复与引用，确认复验结果后关闭修复单。</p>
            <div className="flex flex-wrap gap-2">
              <Button disabled={!!busy || !verificationID} onClick={() => setConfirmationID(verificationID)}>确认答复并关闭</Button>
              {!repeatVerification && <Button variant="secondary" disabled={!!busy} onClick={() => setRepeatVerification(true)}>重新复验</Button>}
            </div>
            <ConfirmDialog
              open={!!confirmationID}
              tone="primary"
              loading={busy === "close"}
              title="确认关闭修复单"
              message="提交关闭即确认复验答复与预期一致，且引用支持答复。"
              confirmLabel="关闭修复单"
              onConfirm={() => void run("close", { verification_id: confirmationID })}
              onCancel={() => setConfirmationID("")}
            />
          </div>
        )}
      </div>
    </Card>
  );
}

function VerifyForm({ item, busy, onVerify }: {
  item: KnowledgeRepair;
  busy: string;
  onVerify: (params: { release_request_id: string; username: string; expected_answer: string }) => void;
}) {
  const [releases, setReleases] = useState<ReleaseOverviewItem[]>([]);
  const [requestId, setRequestId] = useState("");
  const [username, setUsername] = useState(item.verification?.username || "");
  const [expectedAnswer, setExpectedAnswer] = useState(item.expected_answer || "");
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState("");

  const loadReleases = useCallback(async () => {
    setLoading(true);
    setError("");
    try {
      const result = await apiClient.listReleaseOverview();
      setReleases(result.items.filter((release) => release.knowledge_space_id === item.space_id && release.state === "published" && release.request_id));
    } catch (err) {
      setError(localizeFetchError((err as Error).message));
    } finally {
      setLoading(false);
    }
  }, [item.space_id]);

  useEffect(() => { void loadReleases(); }, [loadReleases]);
  const selectedRequestId = releases.some((release) => release.request_id === requestId) ? requestId : "";

  return (
    <section className="space-y-3 border-t border-slate-100 pt-4">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <h3 className="text-sm font-semibold text-slate-900">发布后复验</h3>
        <Button variant="secondary" size="sm" loading={loading} disabled={!!busy} onClick={() => void loadReleases()}>刷新已发布文档</Button>
      </div>
      <p className="text-sm text-slate-600">资料更新后，在<Link href="/release-center" className="mx-1 font-medium text-blue-700 hover:underline">知识发布中心</Link>完成审批。选择修复所对应的发布文档，用有空间访问权限的非管理员账号复跑原问题。</p>
      {error && <p role="alert" className="text-sm text-red-700">{error}</p>}
      {!loading && !error && releases.length === 0 ? (
        <p className="rounded-lg bg-amber-50 px-3 py-2 text-sm text-amber-900">此空间暂无可复验的已审批发布文档。</p>
      ) : (
        <form className="space-y-3" onSubmit={(event) => {
          event.preventDefault();
          onVerify({ release_request_id: selectedRequestId, username: username.trim(), expected_answer: expectedAnswer.trim() });
        }}>
          <div className="grid gap-3 md:grid-cols-2">
            <label className="min-w-0 text-sm font-medium text-slate-700">
              已发布文档
              <Select className="mt-1 block w-full" value={selectedRequestId} onChange={(event) => setRequestId(event.target.value)} required>
                <option value="">选择文档</option>
                {releases.map((release) => <option key={release.request_id} value={release.request_id}>{release.file_name}</option>)}
              </Select>
            </label>
            <label className="min-w-0 text-sm font-medium text-slate-700">
              复验账号用户名
              <Input className="mt-1 block" required maxLength={128} value={username} onChange={(event) => setUsername(event.target.value)} />
            </label>
          </div>
          <label className="block text-sm font-medium text-slate-700">
            预期答复
            <textarea className={textAreaClass} rows={2} required maxLength={2000} value={expectedAnswer} onChange={(event) => setExpectedAnswer(event.target.value)} />
          </label>
          <Button type="submit" loading={busy === "verify"} disabled={loading || !!busy || !selectedRequestId || !username.trim() || !expectedAnswer.trim()}>复验原问题</Button>
        </form>
      )}
    </section>
  );
}

function VerificationResult({ item }: { item: KnowledgeRepair }) {
  const result = item.verification;
  if (!result) return null;

  return (
    <section className="space-y-3 border-t border-slate-100 pt-4">
      <h3 className="text-sm font-semibold text-slate-900">复验结果</h3>
      <p className="text-sm text-slate-600">复验账号 {result.username} · {new Date(result.verified_at).toLocaleString("zh-CN")}</p>
      {(item.status === "closed" || item.status === "verified") && <Badge tone="success">已引用目标发布版本</Badge>}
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
