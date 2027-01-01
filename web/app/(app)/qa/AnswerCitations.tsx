import { ChevronDown } from "lucide-react";
import type { Source } from "@/lib/types";

export function AnswerCitations({ citations }: { citations: Source[] }) {
  return (
    <div className="space-y-2">
      {citations.map((source, index) => (
        <details key={`${source.doc_id}/${source.chunk_id}`} className="group rounded-lg border border-slate-200">
          <summary className="flex cursor-pointer items-center justify-between px-3 py-2 text-sm hover:bg-slate-50">
            <span className="flex items-center gap-2">
              <span className="flex h-5 w-5 shrink-0 items-center justify-center rounded-full bg-blue-50 text-xs font-medium text-blue-600">
                {index + 1}
              </span>
              <span className="min-w-0 break-words">
                <span className="font-medium text-slate-700">{source.file_name || source.doc_id}</span>
                {source.file_name && <span className="mt-0.5 block font-mono text-[11px] text-slate-400">{source.doc_id}</span>}
              </span>
            </span>
            <ChevronDown className="h-3.5 w-3.5 shrink-0 text-slate-400 transition-transform group-open:rotate-180" />
          </summary>
          <div className="border-t border-slate-100 px-3 py-2">
            {(source.effective_date || source.knowledge_base_id || source.applicable_scope) && (
              <p className="mb-1.5 text-xs text-slate-400">
                {[source.effective_date && `生效 ${source.effective_date}`, source.knowledge_base_id, source.applicable_scope]
                  .filter(Boolean)
                  .join(" · ")}
              </p>
            )}
            <p className="break-words text-sm text-slate-600">{source.content}</p>
          </div>
        </details>
      ))}
    </div>
  );
}
