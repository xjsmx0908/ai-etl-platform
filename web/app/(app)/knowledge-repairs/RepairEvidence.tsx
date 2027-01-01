import Link from "next/link";
import { Badge } from "@/components/ui/Badge";
import type { KnowledgeRepairDiagnosis, KnowledgeRepairEvidence, KnowledgeRepairOriginal, KnowledgeRepairTool } from "@/lib/types";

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
  probe: "原问题试问",
  feedback: "原回答记录",
};

const PUBLICATION_STATES: Record<string, string> = {
  draft: "草稿",
  pending: "待发布",
  published: "已发布",
  retired: "已退役",
};

const REFUSAL_LABELS: Record<string, string> = {
  no_evidence: "未找到可用证据",
  exact_evidence_missing: "未找到匹配的编号或标识",
  evidence_filtered: "相关资料无法用于回答",
  insufficient_support: "现有资料不足以支撑回答",
  sensitive_content: "触发了敏感信息保护",
  context_required: "问题缺少必要的上下文",
};

type EvidenceFields = Record<string, unknown>;

function fields(value: unknown): EvidenceFields {
  return value && typeof value === "object" && !Array.isArray(value) ? value as EvidenceFields : {};
}

function field(data: EvidenceFields, key: string) {
  const value = data[key];
  return typeof value === "string" ? value : "";
}

function rows(value: unknown): EvidenceFields[] {
  return Array.isArray(value) ? value.map(fields) : [];
}

export function OriginalAnswerEvidence({ original }: { original?: KnowledgeRepairOriginal }) {
  const reason = original?.refusal_reason;
  const citations = original?.citations ?? [];
  return (
    <section className="space-y-2 border-t border-slate-100 pt-4">
      <h3 className="text-sm font-semibold text-slate-900">原答复记录</h3>
      {reason && <p className="text-sm text-slate-700">原问答未作答 · {REFUSAL_LABELS[reason] || "未记录可识别的原因"}</p>}
      {citations.length > 0 && (
        <>
          <p className="text-sm text-slate-700">原答复引用的资料版本</p>
          <SourceList entries={citations} />
        </>
      )}
      {!reason && <p className="text-sm text-slate-600">当前没有可复核的原答复正文。可按原问题复验，或记录证据不足。</p>}
    </section>
  );
}

export function RepairEvidence({ title, diagnosis, evidence }: {
  title: string;
  diagnosis?: KnowledgeRepairDiagnosis;
  evidence?: KnowledgeRepairEvidence[];
}) {
  const entries = evidence?.filter((entry) => entry.name !== "feedback" || field(fields(entry.data), "answer") ||
    field(fields(entry.data), "text") || !!rows(fields(entry.data).citations).length) ?? [];

  if (!diagnosis && !entries.length) return null;
  return (
    <section className="space-y-3 border-t border-slate-100 pt-4">
      <div className="flex flex-wrap items-center gap-2">
        <h3 className="text-sm font-semibold text-slate-900">{title}</h3>
        {diagnosis && <Badge tone="brand">{DISPOSITIONS[diagnosis.disposition] || "待人工复核"}</Badge>}
      </div>
      {diagnosis && (
        <div className="space-y-1 text-sm text-slate-700">
          <p className="whitespace-pre-wrap break-words">{diagnosis.summary}</p>
          {diagnosis.recommendation && <p className="whitespace-pre-wrap break-words"><strong className="font-medium">建议 </strong>{diagnosis.recommendation}</p>}
        </div>
      )}
      {entries.map((entry) => (
        <details key={entry.id} className="rounded-lg border border-slate-200 px-3 py-2 text-sm">
          <summary className="cursor-pointer text-slate-800">
            {TOOLS[entry.name]}
            {diagnosis?.evidence_ids?.includes(entry.id) && <Badge className="ml-2" tone="info">结论引用</Badge>}
          </summary>
          <EvidenceContent entry={entry} />
        </details>
      ))}
    </section>
  );
}

function EvidenceContent({ entry }: { entry: KnowledgeRepairEvidence }) {
  const data = fields(entry.data);
  if (entry.name === "search") {
    const hits = rows(data.hits);
    const registry = rows(data.registry_matches);
    return (
      <div className="mt-2 space-y-2">
        {hits.length ? <SourceList entries={hits} /> : <p className="text-slate-600">未检索到可用的发布资料。</p>}
        {registry.length > 0 && <p className="font-medium text-slate-800">文档登记记录</p>}
        {registry.length > 0 && <SourceList entries={registry} />}
      </div>
    );
  }
  if (entry.name === "document") return <div className="mt-2"><SourceList entries={[data]} /></div>;
  return (
    <div className="mt-2 space-y-2">
      <p className="whitespace-pre-wrap break-words text-slate-700">{field(data, "answer") || field(data, "text") || "无可查看的答复。"}</p>
      <SourceList entries={rows(data.citations)} />
    </div>
  );
}

function SourceList({ entries }: { entries: EvidenceFields[] }) {
  if (!entries.length) return null;

  return (
    <ul className="space-y-2">
      {entries.map((data, index) => {
        const docId = field(data, "doc_id");
        const fileName = field(data, "file_name") || docId || "资料";
        const content = field(data, "content");
        const version = field(data, "document_version_id") || field(data, "published_version_id");
        const generation = field(data, "generation_id");
        const status = field(data, "publication_status");
        const owner = field(data, "owner");
        const requestId = field(data, "candidate_release_request_id");
        return (
          <li key={`${docId}/${field(data, "chunk_id")}/${index}`} className="space-y-1 rounded-lg bg-slate-50 p-2 text-slate-700">
            {docId ? <Link href={`/documents/${encodeURIComponent(docId)}`} className="break-words font-medium text-blue-700 hover:underline">{fileName}</Link> : fileName}
            {(status || owner || version || generation) && (
              <p className="break-all text-xs text-slate-500">
                {[status && (PUBLICATION_STATES[status] || status), owner && `责任人 ${owner}`, version && `版本 ${version}`, generation && `索引代际 ${generation}`].filter(Boolean).join(" · ")}
              </p>
            )}
            {content && <p className="whitespace-pre-wrap break-words">{content}</p>}
            {requestId && <Link href={`/release-center?request=${encodeURIComponent(requestId)}&document=${encodeURIComponent(docId)}`} className="block text-sm font-medium text-blue-700 hover:underline">查看发布申请</Link>}
          </li>
        );
      })}
    </ul>
  );
}
