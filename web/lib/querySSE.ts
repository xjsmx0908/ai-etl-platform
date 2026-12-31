type QuerySSEStreamHandlers<TSource, TMeta> = {
  onStatus?: (progress: { stage: string; message: string; state: string }) => void;
  onSources?: (sources: TSource[]) => void;
  onDelta?: (text: string) => void;
  onReplace?: (text: string) => void;
  onDone?: (meta: TMeta) => void;
  onError?: (message: string) => void;
};

export async function consumeQuerySSEStream<TSource = unknown, TMeta = { duration: string }>(
  body: ReadableStream<Uint8Array>,
  handlers: QuerySSEStreamHandlers<TSource, TMeta>
): Promise<void> {
  const reader = body.getReader();
  const decoder = new TextDecoder();
  let buffer = "";

  const incompleteAnswer = "连接已中断，回答尚未完成，请重新提问。";
  const handleEvent = (raw: string) => {
    const lines = raw.split("\n");
    let event = "message";
    let data = "";
    for (const line of lines) {
      if (line.startsWith("event:")) event = line.slice(6).trim();
      if (line.startsWith("data:")) data += line.slice(5).trim();
    }
    let payload;
    try {
      payload = JSON.parse(data);
    } catch {
      payload = null;
    }
    if (event === "error") {
      const message = typeof payload?.error === "string" && payload.error ? payload.error : "服务错误";
      if (!handlers.onError) throw new Error(message);
      handlers.onError(message);
      return true;
    }
    if (event === "done" && typeof payload?.duration !== "string") throw new Error(incompleteAnswer);
    if (!payload || typeof payload !== "object") return false;

    switch (event) {
      case "status":
        handlers.onStatus?.({
          stage: payload.stage || "processing",
          message: payload.message || "处理中…",
          state: payload.state || "running",
        });
        break;
      case "sources":
        handlers.onSources?.((payload.sources || []) as TSource[]);
        break;
      case "delta":
        handlers.onDelta?.(payload.text || "");
        break;
      case "replace":
        handlers.onReplace?.(payload.text || "");
        if (payload.sources || payload.citations) {
          handlers.onSources?.((payload.citations || payload.sources || []) as TSource[]);
        }
        break;
      case "done":
        handlers.onDone?.({
          duration: payload.duration,
          token_usage: payload.token_usage,
          prompt_version: payload.prompt_version,
          retrieval: payload.retrieval,
          answer: payload.answer,
          sources: payload.sources,
          citations: payload.citations,
          feedback_id: payload.feedback_id,
          ttft: payload.ttft,
          refusal_reason: payload.refusal_reason,
        } as TMeta);
        return true;
    }
    return false;
  };

  try {
    while (true) {
      const { done, value } = await reader.read();
      if (done) throw new Error(incompleteAnswer);
      buffer += decoder.decode(value, { stream: true });
      let idx;
      while ((idx = buffer.indexOf("\n\n")) >= 0) {
        const event = buffer.slice(0, idx);
        buffer = buffer.slice(idx + 2);
        if (handleEvent(event)) return;
      }
    }
  } finally {
    await reader.cancel().catch(() => undefined);
    reader.releaseLock();
  }
}
