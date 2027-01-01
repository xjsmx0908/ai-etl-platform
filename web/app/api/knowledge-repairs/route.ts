import { NextRequest } from "next/server";
import { proxyBackend } from "@/lib/backendProxy";

export function GET(req: NextRequest) {
  return proxyBackend(req, `/v1/knowledge-repairs${req.nextUrl.search}`);
}

export async function POST(req: NextRequest) {
  return proxyBackend(req, "/v1/knowledge-repairs", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: await req.text(),
  });
}
