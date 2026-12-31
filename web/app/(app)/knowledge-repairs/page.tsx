"use client";

import Link from "next/link";
import { useSearchParams } from "next/navigation";
import { Suspense, useEffect, useState } from "react";
import { RefreshCw, Wrench } from "lucide-react";
import { Badge } from "@/components/ui/Badge";
import { Button } from "@/components/ui/Button";
import { Card } from "@/components/ui/Card";
import { Forbidden } from "@/components/ui/Forbidden";
import { PageHeader } from "@/components/ui/PageHeader";
import { Select } from "@/components/ui/Select";
import { Spinner } from "@/components/ui/Spinner";
import { APIRequestError, apiClient } from "@/lib/apiClient";
import { useAuth } from "@/lib/auth";
import { spaceLabel } from "@/lib/docDisplay";
import { localizeFetchError } from "@/lib/fetchErrors";
import type { KnowledgeRepair, KnowledgeRepairStatusFilter, KnowledgeSpace } from "@/lib/types";
import { RepairDetail, STATUS_LABELS, repairStatusLabel, textAreaClass } from "./RepairDetail";

const PAGE_SIZE = 25;

function caseHref(id: string) {
  return `/knowledge-repairs?case=${encodeURIComponent(id)}`;
}

export default function KnowledgeRepairsPage() {
  const { isAdmin } = useAuth();
  return isAdmin ? <Suspense fallback={<Spinner />}><RepairWorkspace /></Suspense> : <Forbidden />;
}

function RepairWorkspace() {
  const params = useSearchParams();
  const directId = params.get("case") || "";
  const [spaces, setSpaces] = useState<KnowledgeSpace[]>([]);
  const [items, setItems] = useState<KnowledgeRepair[]>([]);
  const [current, setCurrent] = useState<KnowledgeRepair | null>(null);
  const [spaceFilter, setSpaceFilter] = useState("");
  const [statusFilter, setStatusFilter] = useState<KnowledgeRepairStatusFilter>("active");
  const [page, setPage] = useState(0);
  const [revision, setRevision] = useState(0);
  const [listLoading, setListLoading] = useState(true);
  const [detailLoading, setDetailLoading] = useState(false);
  const [busy, setBusy] = useState("");
  const [listError, setListError] = useState("");
  const [detailError, setDetailError] = useState("");
  const selectedId = directId || items[0]?.id || "";

  useEffect(() => {
    let active = true;
    apiClient.listKnowledgeSpaces().then((data) => {
      if (active) setSpaces(data.items.filter((space) => space.id !== "user-uploads"));
    }).catch((err: Error) => {
      if (active) setListError(localizeFetchError(err.message));
    });
    return () => { active = false; };
  }, [revision]);

  useEffect(() => {
    const controller = new AbortController();
    setListLoading(true);
    setListError("");
    apiClient.listKnowledgeRepairs({
      space_id: spaceFilter,
      status: statusFilter,
      offset: page * PAGE_SIZE,
    }, controller.signal).then((cases) => {
      if (!controller.signal.aborted) setItems(cases);
    }).catch((err: Error) => {
      if (!controller.signal.aborted) setListError(localizeFetchError(err.message));
    }).finally(() => {
      if (!controller.signal.aborted) setListLoading(false);
    });
    return () => controller.abort();
  }, [page, revision, spaceFilter, statusFilter]);

  useEffect(() => {
    if (!selectedId) return;
    const controller = new AbortController();
    setDetailLoading(true);
    setDetailError("");
    apiClient.getKnowledgeRepair(selectedId, controller.signal).then((item) => {
      if (!controller.signal.aborted) setCurrent(item);
    }).catch((err: Error) => {
      if (controller.signal.aborted) return;
      setCurrent(null);
      setDetailError(err instanceof APIRequestError && [403, 404].includes(err.status)
        ? "该修复单不存在，或你没有访问权限。"
        : localizeFetchError(err.message));
    }).finally(() => {
      if (!controller.signal.aborted) setDetailLoading(false);
    });
    return () => controller.abort();
  }, [selectedId, revision]);

  function resetSelection() {
    if (directId) window.history.replaceState(null, "", "/knowledge-repairs");
  }

  function showCase(item: KnowledgeRepair) {
    window.history.replaceState(null, "", caseHref(item.id));
    setCurrent(item);
    setRevision((value) => value + 1);
  }

  const detail = current?.id === selectedId ? current : null;
  return (
    <div className="space-y-5">
      <PageHeader
        icon={Wrench}
        title="疑难知识修复"
        description="复核用户疑点和 Agent 证据，决定如何处理并向用户回传结果。"
        actions={<Button variant="secondary" size="sm" icon={RefreshCw} loading={listLoading} disabled={!!busy} onClick={() => setRevision((value) => value + 1)}>刷新工单</Button>}
      />
      <div className="grid items-start gap-4 xl:grid-cols-[minmax(280px,352px)_minmax(0,1fr)]">
        <div className="space-y-4">
          <Card header="修复工单" padding="none">
            <div className="grid grid-cols-2 gap-2 px-4 py-3">
              <label className="min-w-0 text-sm text-slate-700">
                处理状态
                <Select className="mt-1 block w-full" value={statusFilter} disabled={!!busy} onChange={(event) => {
                  setStatusFilter(event.target.value as KnowledgeRepairStatusFilter);
                  setPage(0);
                  resetSelection();
                }}>
                  <option value="active">处理中</option>
                  <option value="closed">已结案</option>
                  <option value="all">全部工单</option>
                  {Object.entries(STATUS_LABELS).filter(([status]) => status !== "closed").map(([status, label]) => <option key={status} value={status}>{label}</option>)}
                </Select>
              </label>
              <label className="min-w-0 text-sm text-slate-700">
                知识空间
                <Select className="mt-1 block w-full" value={spaceFilter} disabled={!!busy} onChange={(event) => {
                  setSpaceFilter(event.target.value);
                  setPage(0);
                  resetSelection();
                }}>
                  <option value="">全部空间</option>
                  {spaces.filter((space) => space.active).map((space) => <option key={space.id} value={space.id}>{space.name}</option>)}
                </Select>
              </label>
            </div>
            {listError && <p role="alert" className="px-4 py-3 text-sm text-red-700">{listError}</p>}
            {listLoading ? <Spinner /> : items.length > 0 ? (
              <ul className="max-h-[30rem] divide-y divide-slate-100 overflow-y-auto">
                {items.map((item) => (
                  <li key={item.id}>
                    <Link
                      href={caseHref(item.id)}
                      aria-current={selectedId === item.id ? "page" : undefined}
                      aria-disabled={!!busy}
                      onClick={(event) => { if (busy) event.preventDefault(); }}
                      className={`block w-full px-4 py-3 text-left hover:bg-slate-50 ${selectedId === item.id ? "bg-blue-50" : ""}`}
                    >
                      <span className="block truncate text-sm font-medium text-slate-900">{item.question}</span>
                      <span className="mt-1 flex items-center justify-between gap-2">
                        <span className="truncate text-xs text-slate-500">{spaceLabel(item.space_id, spaces)}</span>
                        <Badge className="shrink-0">{repairStatusLabel(item)}</Badge>
                      </span>
                    </Link>
                  </li>
                ))}
              </ul>
            ) : !listError && <p className="px-4 py-5 text-sm text-slate-500">当前筛选条件下没有修复工单。</p>}
            {(page > 0 || items.length === PAGE_SIZE) && (
              <div className="flex items-center justify-between gap-2 px-4 py-3">
                <Button size="sm" variant="secondary" disabled={page === 0 || listLoading || !!busy} onClick={() => { resetSelection(); setPage((value) => value - 1); }}>上一页</Button>
                <span className="text-sm text-slate-600">第 {page + 1} 页</span>
                <Button size="sm" variant="secondary" disabled={items.length < PAGE_SIZE || listLoading || !!busy} onClick={() => { resetSelection(); setPage((value) => value + 1); }}>下一页</Button>
              </div>
            )}
          </Card>
          <CreateCase spaces={spaces.filter((space) => space.active)} busy={busy} setBusy={setBusy} onCreate={showCase} loading={listLoading} />
        </div>
        {detailError && selectedId ? <Card><p role="alert" className="text-sm text-red-700">{detailError}</p></Card> : detail ? (
          <RepairDetail key={detail.id} item={detail} spaceName={spaceLabel(detail.space_id, spaces)} busy={busy || (listLoading || detailLoading ? "loading" : "")} revision={revision} setBusy={setBusy} onUpdate={showCase} />
        ) : selectedId && <Card><Spinner /></Card>}
      </div>
    </div>
  );
}

function CreateCase({ spaces, busy, setBusy, onCreate, loading }: {
  spaces: KnowledgeSpace[];
  busy: string;
  setBusy: (operation: string) => void;
  onCreate: (item: KnowledgeRepair) => void;
  loading: boolean;
}) {
  const [spaceId, setSpaceId] = useState("");
  const [question, setQuestion] = useState("");
  const [expectedAnswer, setExpectedAnswer] = useState("");
  const [error, setError] = useState("");
  const selectedSpaceId = spaces.find((space) => space.id === spaceId)?.id || spaces[0]?.id || "";

  async function create(event: React.FormEvent<HTMLFormElement>) {
    event.preventDefault();
    setBusy("create");
    setError("");
    try {
      onCreate(await apiClient.createKnowledgeRepair({
        space_id: selectedSpaceId,
        question: question.trim(),
        expected_answer: expectedAnswer.trim() || undefined,
      }));
      setQuestion("");
      setExpectedAnswer("");
    } catch (err) {
      setError(localizeFetchError((err as Error).message));
    } finally {
      setBusy("");
    }
  }

  return (
    <Card padding="sm">
      <details>
        <summary className="cursor-pointer text-sm font-semibold text-slate-700">手动建单</summary>
        <div className="mt-3">
          {error && <p role="alert" className="mb-3 text-sm text-red-700">{error}</p>}
          {loading && spaces.length === 0 ? <Spinner /> : spaces.length === 0 ? (
            <p className="text-sm text-slate-600">请先在<Link href="/data" className="mx-1 font-medium text-blue-700 hover:underline">数据接入</Link>中创建受管知识空间。</p>
          ) : (
            <form onSubmit={(event) => void create(event)} className="space-y-3">
              <label className="block text-sm font-medium text-slate-700">
                受管知识空间
                <Select className="mt-1 block w-full" value={selectedSpaceId} onChange={(event) => setSpaceId(event.target.value)} required>
                  {spaces.map((space) => <option key={space.id} value={space.id}>{space.name}</option>)}
                </Select>
              </label>
              <label className="block text-sm font-medium text-slate-700">
                原问题
                <textarea required maxLength={2000} rows={3} className={textAreaClass} value={question} onChange={(event) => setQuestion(event.target.value)} />
              </label>
              <label className="block text-sm font-medium text-slate-700">
                预期答复（可选）
                <textarea maxLength={2000} rows={2} className={textAreaClass} value={expectedAnswer} onChange={(event) => setExpectedAnswer(event.target.value)} />
              </label>
              <Button type="submit" loading={busy === "create"} disabled={loading || !!busy || !selectedSpaceId || !question.trim()}>创建修复单</Button>
            </form>
          )}
        </div>
      </details>
    </Card>
  );
}
