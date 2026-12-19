export const dynamic = "force-dynamic";

/** Liveness of the web process itself; the API has its own probes. */
export function GET() {
  return Response.json({ status: "ok" }, { headers: { "cache-control": "no-store" } });
}
