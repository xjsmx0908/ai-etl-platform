"use client";

import Link from "next/link";
import { useCallback, useEffect, useState } from "react";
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
import type { KnowledgeRepair, KnowledgeSpace } from "@/lib/types";
import { RepairDetail, STATUS_LABELS, textAreaClass } from "./RepairDetail";

const SELECTION_KEY = "knowledge-repair-selected-id";

function rememberSelection(id: string | null) {
  try {
    if (id) window.sessionStorage.setItem(SELECTION_KEY, id);
    else window.sessionStorage.removeItem(SELECTION_KEY);
  } catch {
    return;
  }
}

export default function KnowledgeRepairsPage() {
  const { isAdmin } = useAuth();
  return isAdmin ? <RepairWorkspace /> : <Forbidden />;
}

function RepairWorkspace() {
  const [spaces, setSpaces] = useState<KnowledgeSpace[]>([]);
  const [items, setItems] = useState<KnowledgeRepair[]>([]);
  const [current, setCurrent] = useState<KnowledgeRepair | null>(null);
  const [spaceId, setSpaceId] = useState("");
  const [question, setQuestion] = useState("");
  const [expectedAnswer, setExpectedAnswer] = useState("");
  const [loading, setLoading] = useState(true);
  const [busy, setBusy] = useState("");
  const [error, setError] = useState("");
  const selectedSpaceId = spaceId || spaces[0]?.id || "";
  const visibleItems = current && !items.some((item) => item.id === current.id) ? [current, ...items] : items;

  const load = useCallback(async (selectedId?: string, signal?: AbortSignal) => {
    setLoading(true);
    setError("");
    try {
      const [spaceData, cases] = await Promise.all([
        apiClient.listKnowledgeSpaces(),
        apiClient.listKnowledgeRepairs(),
      ]);
      if (signal?.aborted) return;
      const managed = spaceData.items.filter((space) => space.active && space.id !== "user-uploads");
      setSpaces(managed);
      setItems(cases);
      let rememberedId = selectedId;
      if (!rememberedId) {
        try {
          rememberedId = window.sessionStorage.getItem(SELECTION_KEY) ?? undefined;
        } catch {
          rememberedId = undefined;
        }
      }
      const id = rememberedId ?? cases[0]?.id;
      let selected: KnowledgeRepair | null = null;
      try {
        if (id) selected = await apiClient.getKnowledgeRepair(id);
      } catch (err) {
        if (signal?.aborted) return;
        if (!rememberedId || !(err instanceof APIRequestError) || (err.status !== 403 && err.status !== 404)) throw err;
        setCurrent(null);
        const availableCases = cases.filter((item) => item.id !== rememberedId);
        setItems(availableCases);
        rememberSelection(null);
        const fallbackId = availableCases[0]?.id;
        if (fallbackId) selected = await apiClient.getKnowledgeRepair(fallbackId);
      }
      if (!signal?.aborted) setCurrent(selected);
    } catch (err) {
      if (!signal?.aborted) setError(localizeFetchError((err as Error).message));
    } finally {
      if (!signal?.aborted) setLoading(false);
    }
  }, []);

  useEffect(() => {
    const controller = new AbortController();
    void load(undefined, controller.signal);
    return () => controller.abort();
  }, [load]);
  useEffect(() => {
    if (current?.id) rememberSelection(current.id);
  }, [current?.id]);

  function showCase(item: KnowledgeRepair) {
    setCurrent(item);
    setItems((entries) => [item, ...entries.filter((entry) => entry.id !== item.id)]);
  }

  async function create(event: React.FormEvent) {
    event.preventDefault();
    setBusy("create");
    setError("");
    try {
      const item = await apiClient.createKnowledgeRepair({
        space_id: selectedSpaceId,
        question: question.trim(),
        expected_answer: expectedAnswer.trim() || undefined,
      });
      showCase(item);
      setQuestion("");
      setExpectedAnswer("");
    } catch (err) {
      setError(localizeFetchError((err as Error).message));
    } finally {
      setBusy("");
    }
  }

  async function select(id: string) {
    setBusy("select");
    setError("");
    try {
      setCurrent(await apiClient.getKnowledgeRepair(id));
    } catch (err) {
      setError(localizeFetchError((err as Error).message));
    } finally {
      setBusy("");
    }
  }

  return (
    <div className="space-y-5">
      <PageHeader
        icon={Wrench}
        title="疑难知识修复"
        description="处理 Agent 转来的疑难问答，更新资料后复验原问题。"
        actions={<Button variant="secondary" size="sm" icon={RefreshCw} loading={loading} disabled={!!busy} onClick={() => void load(current?.id)}>刷新</Button>}
      />
      {error && <p role="alert" className="rounded-lg bg-red-50 px-4 py-3 text-sm text-red-700">{error}</p>}
      <div className="grid items-start gap-4 xl:grid-cols-[minmax(280px,352px)_minmax(0,1fr)]">
        <div className="space-y-4">
          <Card header="修复记录" padding="none">
            {loading ? <Spinner /> : visibleItems.length ? (
              <ul className="max-h-[30rem] divide-y divide-slate-100 overflow-y-auto">
                {visibleItems.map((item) => (
                  <li key={item.id}>
                    <button
                      type="button"
                      disabled={!!busy}
                      aria-pressed={current?.id === item.id}
                      onClick={() => void select(item.id)}
                      className={`w-full px-4 py-3 text-left hover:bg-slate-50 ${current?.id === item.id ? "bg-blue-50" : ""}`}
                    >
                      <span className="block truncate text-sm font-medium text-slate-900">{item.question}</span>
                      <span className="mt-1 flex items-center justify-between gap-2">
                        <span className="truncate text-xs text-slate-500">{spaceLabel(item.space_id, spaces)}</span>
                        <Badge className="shrink-0">{STATUS_LABELS[item.status]}</Badge>
                      </span>
                    </button>
                  </li>
                ))}
              </ul>
            ) : !error && <p className="px-4 py-5 text-sm text-slate-500">暂无修复单。</p>}
          </Card>
          <Card padding="sm">
            <details>
              <summary className="cursor-pointer text-sm font-semibold text-slate-700">手动建单</summary>
              <div className="mt-3">
                {loading && spaces.length === 0 ? <Spinner /> : !error && spaces.length === 0 ? (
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
        </div>
        {current && (
          <RepairDetail key={current.id} item={current} spaceName={spaceLabel(current.space_id, spaces)} busy={busy || (loading ? "loading" : "")} setBusy={setBusy} onUpdate={showCase} />
        )}
      </div>
    </div>
  );
}
