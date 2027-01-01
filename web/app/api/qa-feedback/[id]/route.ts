import { NextRequest } from "next/server";
import { proxyBackend } from "@/lib/backendProxy";

type FeedbackContext = { params: Promise<{ id: string }> };

async function proxyFeedback(req: NextRequest, { params }: FeedbackContext, init?: RequestInit) {
  const { id } = await params;
  const response = await proxyBackend(req, `/v1/qa-feedback/${encodeURIComponent(id)}`, init);
  response.headers.set("Cache-Control", "no-store");
  return response;
}

export async function GET(req: NextRequest, context: FeedbackContext) {
  return proxyFeedback(req, context);
}

export async function POST(req: NextRequest, context: FeedbackContext) {
  return proxyFeedback(req, context, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: await req.text(),
  });
}
