import { useEffect, useState } from "react";
import Link from "next/link";
import { useSearchParams } from "next/navigation";
import { Button } from "@/components/ui/Button";
import { Card } from "@/components/ui/Card";
import { APIRequestError, apiClient } from "@/lib/apiClient";
import { isTransientFetchError } from "@/lib/fetchErrors";
import type { AnswerFeedback as Feedback, AnswerFeedbackStatus } from "@/lib/types";
import { AnswerCitations } from "./AnswerCitations";

const STATUS_TEXT: Record<AnswerFeedbackStatus, string> = {
  queued: "已收到反馈，正在等待核查。",
  running: "正在核查回答及引用。",
  confirmed: "已核查，现有资料支持原回答。",
  corrected: "已核查，找到更新的回答。",
  needs_review: "现有证据不足，暂时无法确认这条回答。",
  resolved: "管理员已确认复验结果。你可以重新提问，查看最新答复。",
  failed: "本次自动核查未完成。",
};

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
  const [expanded, setExpanded] = useState(false);
  const [note, setNote] = useState("");
  const [submitting, setSubmitting] = useState(false);
  const [feedback, setFeedback] = useState<Feedback>();
  const [error, setError] = useState("");

  if (feedback) return <FeedbackProgress id={id} initialFeedback={feedback} />;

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
          placeholder="例如引用与问题不符，或想确认资料是否仍有效"
        />
      </label>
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

export function LinkedAnswerFeedback({ activeId }: { activeId?: string }) {
  const id = useSearchParams().get("feedback");
  if (!id || id === activeId) return null;

  return (
    <Card>
      <h2 className="mb-3 text-sm font-semibold text-slate-700">回答反馈进度</h2>
      <FeedbackProgress key={id} id={id} />
    </Card>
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
  const statusText = awaitingReview
    ? "已转交管理员处理。"
    : feedback ? STATUS_TEXT[feedback.status] : "正在获取反馈进度…";

  return (
    <div className="space-y-3">
      {(!error || feedback) && <p role="status" className="text-sm text-slate-700">{statusText}</p>}
      {error && <p role="alert" className="text-sm text-red-700">{error.message}</p>}
      {correction && (
        <div className="space-y-2 rounded-lg bg-blue-50/60 p-3">
          <h3 className="text-sm font-semibold text-slate-800">{feedback?.status === "corrected" ? "更正后的回答" : "核查依据"}</h3>
          <p className="whitespace-pre-wrap break-words text-sm text-slate-700">{correction.answer}</p>
          {!!correction.citations?.length && <AnswerCitations citations={correction.citations} />}
        </div>
      )}
      <div className="flex flex-wrap items-center gap-3">
        {initialFeedback && (
          <Link href={`/qa?feedback=${encodeURIComponent(id)}`} className="text-sm font-medium text-blue-700 hover:underline">
            打开可保存的进度链接
          </Link>
        )}
        {(error?.retryable || awaitingReview) && (
          <Button type="button" size="sm" variant="secondary" onClick={() => setRefresh((attempt) => attempt + 1)}>刷新进度</Button>
        )}
      </div>
    </div>
  );
}
