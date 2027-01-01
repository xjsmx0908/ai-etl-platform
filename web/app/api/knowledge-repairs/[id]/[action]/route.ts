import { NextRequest } from "next/server";
import { proxyBackend } from "@/lib/backendProxy";

export async function POST(req: NextRequest, { params }: { params: Promise<{ id: string; action: string }> }) {
  const { id, action } = await params;
  if (action !== "diagnose" && action !== "triage" && action !== "verify" && action !== "close") {
    return Response.json({ error: "未找到此操作" }, { status: 404 });
  }
  return proxyBackend(req, `/v1/knowledge-repairs/${encodeURIComponent(id)}/${action}`, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: await req.text(),
  });
}
