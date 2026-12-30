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
import { apiClient } from "@/lib/apiClient";
import { useAuth } from "@/lib/auth";
import { spaceLabel } from "@/lib/docDisplay";
import { localizeFetchError } from "@/lib/fetchErrors";
import type { KnowledgeRepair, KnowledgeSpace } from "@/lib/types";
import { RepairDetail, STATUS_LABELS, textAreaClass } from "./RepairDetail";

const SELECTION_KEY = "knowledge-repair-selected-id";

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

  const load = useCallback(async (selectedId?: string) => {
    setLoading(true);
    setError("");
    try {
      const [spaceData, cases] = await Promise.all([
        apiClient.listKnowledgeSpaces(),
        apiClient.listKnowledgeRepairs(),
      ]);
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
      const id = cases.find((item) => item.id === rememberedId)?.id ?? cases[0]?.id;
      setCurrent(id ? await apiClient.getKnowledgeRepair(id) : null);
    } catch (err) {
      setError(localizeFetchError((err as Error).message));
    } finally {
      setLoading(false);
    }
  }, []);

  useEffect(() => { void load(); }, [load]);
  useEffect(() => {
    if (!current?.id) return;
    try {
      window.sessionStorage.setItem(SELECTION_KEY, current.id);
    } catch {
      return;
    }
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
            {loading ? <Spinner /> : items.length ? (
              <ul className="max-h-[30rem] divide-y divide-slate-100 overflow-y-auto">
                {items.map((item) => (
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
