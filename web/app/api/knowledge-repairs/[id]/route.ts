import { NextRequest } from "next/server";
import { proxyBackend } from "@/lib/backendProxy";

export async function GET(req: NextRequest, { params }: { params: Promise<{ id: string }> }) {
  const { id } = await params;
  return proxyBackend(req, `/v1/knowledge-repairs/${encodeURIComponent(id)}`);
}
