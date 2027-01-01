import { useEffect, useRef, useState } from "react";
import Link from "next/link";
import { useSearchParams } from "next/navigation";
import { Button } from "@/components/ui/Button";
import { Card } from "@/components/ui/Card";
import { APIRequestError, apiClient } from "@/lib/apiClient";
import { isTransientFetchError } from "@/lib/fetchErrors";
import type { AnswerFeedback as Feedback, AnswerFeedbackHistory, AnswerFeedbackStatus, KnowledgeRepairOutcome } from "@/lib/types";
import { AnswerCitations } from "./AnswerCitations";

const STATUS_TEXT: Record<AnswerFeedbackStatus, string> = {
  queued: "已收到反馈，正在等待核查。",
  running: "正在核查回答及引用。",
  confirmed: "已核查，现有资料支持原回答。",
  corrected: "已核查，找到更新的回答。",
  needs_review: "现有证据不足，暂时无法确认这条回答。",
  resolved: "管理员已处理这条反馈。",
  failed: "本次自动核查未完成。",
};

const HISTORY_STATUS: Record<AnswerFeedbackStatus | "completed", string> = {
  queued: "等待核查",
  running: "核查中",
  confirmed: "核查完成",
  corrected: "核查完成",
  completed: "核查完成",
  needs_review: "待补充线索",
  resolved: "已结案",
  failed: "核查未完成",
};

const RESOLUTION_LABELS: Record<KnowledgeRepairOutcome, string> = {
  no_change: "维持原回答",
  not_determined: "证据不足，未能确认原回答",
  corrected: "已完成修复",
};

function feedbackLink(id: string) {
  return `/qa?feedback=${encodeURIComponent(id)}#answer-feedback-progress`;
}

const feedbackDate = new Intl.DateTimeFormat("zh-CN", {
  year: "numeric", month: "numeric", day: "numeric", hour: "2-digit", minute: "2-digit",
});

const POLL_INTERVAL_MS = 3000;
const MAX_POLL_RETRIES = 3;

function isPollingStatus(status: AnswerFeedbackStatus) {
  return status === "queued" || status === "running";
}

function feedbackUnavailable(error: unknown) {
  return error instanceof APIRequestError && (error.status === 403 || error.status === 404);
}

function canRetryProgress(error: unknown) {
  if (error instanceof APIRequestError) {
    return error.status === 408 || error.status === 429 || error.status >= 500;
  }
  return error instanceof Error && isTransientFetchError(error.message);
}

export function AnswerFeedback({ id }: { id: string }) {
  const linkedId = useSearchParams().get("feedback");
  const [expanded, setExpanded] = useState(false);
  const [note, setNote] = useState("");
  const [submitting, setSubmitting] = useState(false);
  const [feedback, setFeedback] = useState<Feedback>();
  const [error, setError] = useState("");

  if (linkedId === id) return null;

  if (feedback) return (
    <div id={!linkedId ? "answer-feedback-progress" : undefined}>
      <FeedbackProgress id={id} initialFeedback={feedback} />
    </div>
  );

  async function submit(event: React.FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (submitting) return;
    setSubmitting(true);
    setError("");
    try {
      setFeedback(await apiClient.submitAnswerFeedback(id, note.trim()));
    } catch (error) {
      setError(feedbackUnavailable(error) ? "此回答的反馈入口已失效，请重新提问。" : "暂时无法提交反馈，请重试。");
    } finally {
      setSubmitting(false);
    }
  }

  return expanded ? (
    <form onSubmit={submit} className="space-y-2">
      <label className="block text-sm font-medium text-slate-700">
        哪里需要核实（选填）
        <textarea
          value={note}
          onChange={(event) => setNote(event.target.value)}
          disabled={submitting}
          maxLength={1000}
          rows={2}
          className="mt-1 block w-full rounded-lg border border-slate-300 px-3 py-2 text-sm font-normal focus:border-blue-500 focus:outline-none focus:ring-1 focus:ring-blue-500"
          placeholder="例如问的是 A 型号，引用的是 B 型号"
        />
      </label>
      <p className="text-xs text-slate-500">需要人工核查时，管理员会看到你的说明。请避免填写个人或机密信息。</p>
      {error && <p role="alert" className="text-sm text-red-700">{error}</p>}
      <div className="flex flex-wrap gap-2">
        <Button type="submit" size="sm" loading={submitting}>提交核查</Button>
        <Button type="button" size="sm" variant="ghost" disabled={submitting} onClick={() => setExpanded(false)}>取消</Button>
      </div>
    </form>
  ) : (
    <Button type="button" size="sm" variant="secondary" onClick={() => setExpanded(true)}>对此答案有疑问？</Button>
  );
}

export function AnswerFeedbackRecords({ spaces }: { spaces: { id: string; name: string }[] }) {
  const [expanded, setExpanded] = useState(false);
  const [history, setHistory] = useState<AnswerFeedbackHistory>();
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState("");
  const request = useRef<AbortController>();

  useEffect(() => () => {
    request.current?.abort();
  }, []);

  async function load(before?: string) {
    request.current?.abort();
    const controller = new AbortController();
    request.current = controller;
    setLoading(true);
    setError("");
    try {
      const page = await apiClient.listAnswerFeedback(before, controller.signal);
      if (controller.signal.aborted) return;
      setHistory((previous) => ({
        items: before ? [...(previous?.items ?? []), ...page.items] : page.items,
        next_cursor: page.next_cursor,
      }));
    } catch (error) {
      if (controller.signal.aborted) return;
      if (feedbackUnavailable(error)) setHistory(undefined);
      setError(feedbackUnavailable(error) ? "当前无法查看回答反馈。" : "暂时无法加载反馈记录，请重试。");
    } finally {
      if (!controller.signal.aborted) setLoading(false);
    }
  }

  return (
    <div className="space-y-3">
      <Button
        type="button" size="sm" variant="secondary" aria-expanded={expanded} aria-controls="answer-feedback-records"
        onClick={() => { setExpanded(!expanded); if (!expanded) void load(); }}
      >我的回答反馈</Button>
      <div id="answer-feedback-records" hidden={!expanded}>
        <Card className="space-y-3">
          {error && <p role="alert" className="text-sm text-red-700">{error}</p>}
          {loading && <p role="status" className="text-sm text-slate-600">正在加载反馈记录…</p>}
          {history?.items.length === 0 && !loading && <p className="text-sm text-slate-600">没有可查看的反馈记录。</p>}
          {!!history?.items.length && (
            <ul className="divide-y divide-slate-100">
              {history.items.map((item) => (
                <li key={item.id} className="space-y-1 py-2 text-sm">
                  <Link href={feedbackLink(item.id)} className="block break-words font-medium text-blue-700 hover:underline">
                    {item.question}
                  </Link>
                  <p className="text-xs text-slate-600">
                    {item.review_queued ? "已转交管理员" : HISTORY_STATUS[item.status]}
                    {spaces.find((space) => space.id === item.space_id) && ` · ${spaces.find((space) => space.id === item.space_id)?.name}`}
                    {` · ${feedbackDate.format(new Date(item.submitted_at))}`}
                  </p>
                </li>
              ))}
            </ul>
          )}
          <div className="flex flex-wrap gap-2">
            <Button type="button" size="sm" variant="secondary" disabled={loading} onClick={() => void load()}>刷新记录</Button>
            {history?.next_cursor && (
              <Button type="button" size="sm" variant="secondary" disabled={loading} onClick={() => void load(history.next_cursor)}>加载更多</Button>
            )}
          </div>
        </Card>
      </div>
    </div>
  );
}

export function LinkedAnswerFeedback() {
  const id = useSearchParams().get("feedback");
  if (!id) return null;

  return (
    <div id="answer-feedback-progress">
      <Card>
        <h2 className="mb-3 text-sm font-semibold text-slate-700">回答反馈进度</h2>
        <FeedbackProgress key={id} id={id} />
      </Card>
    </div>
  );
}

function FeedbackProgress({ id, initialFeedback }: { id: string; initialFeedback?: Feedback }) {
  const [feedback, setFeedback] = useState(initialFeedback);
  const [refresh, setRefresh] = useState(0);
  const [error, setError] = useState<{ message: string; retryable: boolean }>();

  useEffect(() => {
    const controller = new AbortController();
    let timer: ReturnType<typeof setTimeout> | undefined;
    let retries = 0;

    async function load() {
      try {
        const result = await apiClient.getAnswerFeedback(id, controller.signal);
        if (controller.signal.aborted) return;
        setFeedback(result);
        setError(undefined);
        retries = 0;
        if (isPollingStatus(result.status)) timer = setTimeout(load, POLL_INTERVAL_MS);
      } catch (error) {
        if (controller.signal.aborted) return;
        if (feedbackUnavailable(error)) {
          setFeedback(undefined);
          setError({ message: "这条反馈不存在、已过期或你无权查看。", retryable: false });
        } else if (canRetryProgress(error) && retries < MAX_POLL_RETRIES) {
          timer = setTimeout(load, POLL_INTERVAL_MS * 2 ** retries);
          retries += 1;
          setError({ message: "暂时无法获取最新进度，正在重试。", retryable: true });
        } else {
          setError({ message: "暂时无法获取最新进度，请重试。", retryable: true });
        }
      }
    }

    if (!initialFeedback || refresh > 0) void load();
    else if (isPollingStatus(initialFeedback.status)) timer = setTimeout(load, POLL_INTERVAL_MS);

    return () => {
      clearTimeout(timer);
      controller.abort();
    };
  }, [id, initialFeedback, refresh]);

  const correction = feedback?.correction;
  const awaitingReview = feedback?.status === "needs_review" && feedback.review_queued === true;
  const resolution = feedback?.resolution;
  const canAskAgain = (feedback?.status === "needs_review" && !awaitingReview) ||
    feedback?.status === "failed" || resolution?.outcome === "not_determined";
  const statusText = awaitingReview
    ? "已转交管理员处理。"
    : feedback ? STATUS_TEXT[feedback.status] : "正在获取反馈进度…";

  return (
    <div className="space-y-3">
      {feedback && (
        <div className="space-y-1">
          {!initialFeedback && <p className="break-words text-sm font-semibold text-slate-800">{feedback.question}</p>}
          <p className="text-xs text-slate-600">
            提交于 <time dateTime={feedback.submitted_at}>{feedbackDate.format(new Date(feedback.submitted_at))}</time>
          </p>
          <p className="text-xs text-slate-600">
            {feedback.expires_at ? (
              <>可查看至 <time dateTime={feedback.expires_at}>{feedbackDate.format(new Date(feedback.expires_at))}</time></>
            ) : "结案后 30 天内可查看结果。"}
          </p>
        </div>
      )}
      {(!error || feedback) && <p role="status" className="text-sm text-slate-700">{statusText}</p>}
      {error && <p role="alert" className="text-sm text-red-700">{error.message}</p>}
      {resolution && (
        <div className="space-y-1 rounded-lg bg-blue-50/60 p-3">
          <h3 className="text-sm font-semibold text-slate-800">{RESOLUTION_LABELS[resolution.outcome]}</h3>
          <p className="whitespace-pre-wrap break-words text-sm text-slate-700">{resolution.reason}</p>
        </div>
      )}
      {correction && (
        <div className="space-y-2 rounded-lg bg-blue-50/60 p-3">
          <h3 className="text-sm font-semibold text-slate-800">{feedback?.status === "corrected" ? "更正后的回答" : "核查依据"}</h3>
          <p className="whitespace-pre-wrap break-words text-sm text-slate-700">{correction.answer}</p>
          {!!correction.citations?.length && <AnswerCitations citations={correction.citations} />}
        </div>
      )}
      <div className="flex flex-wrap items-center gap-3">
        {initialFeedback && (
          <Link href={feedbackLink(id)} className="text-sm font-medium text-blue-700 hover:underline">
            打开可保存的进度链接
          </Link>
        )}
        {canAskAgain && (
          <a href="#qa-question" className="text-sm font-medium text-blue-700 hover:underline">补充型号或资料名称后重新提问</a>
        )}
        {(error?.retryable || awaitingReview) && (
          <Button type="button" size="sm" variant="secondary" onClick={() => setRefresh((attempt) => attempt + 1)}>刷新进度</Button>
        )}
      </div>
    </div>
  );
}
