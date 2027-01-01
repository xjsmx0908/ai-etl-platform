import { NextRequest } from "next/server";
import { proxyBackend } from "@/lib/backendProxy";

export async function GET(req: NextRequest) {
  const before = req.nextUrl.searchParams.get("before");
  const suffix = before ? `?before=${encodeURIComponent(before)}` : "";
  const response = await proxyBackend(req, `/v1/qa-feedback${suffix}`);
  response.headers.set("Cache-Control", "private, no-store");
  return response;
}
