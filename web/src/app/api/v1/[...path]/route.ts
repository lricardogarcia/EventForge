import type { NextRequest } from "next/server";

// Same-origin gateway to the API. The browser never needs to know the API's
// address, and the session cookie stays first-party.
export const dynamic = "force-dynamic";

const REQUEST_HEADERS = ["accept", "authorization", "content-type", "idempotency-key", "origin", "traceparent", "x-forwarded-for", "x-request-id"];
const RESPONSE_HEADERS = ["cache-control", "content-type", "retry-after", "www-authenticate", "x-request-id"];
const SESSION_COOKIE = /(?:^|;\s*)((?:__Host-)?ef_session=[^;]*)/;

async function forward(request: NextRequest): Promise<Response> {
  const base = process.env.API_INTERNAL_URL;
  if (!base) return unavailable("API_INTERNAL_URL is not configured");

  const headers = new Headers();
  for (const name of REQUEST_HEADERS) {
    const value = request.headers.get(name);
    if (value !== null) headers.set(name, value);
  }
  const cookie = request.headers.get("cookie")?.match(SESSION_COOKIE)?.[1];
  if (cookie) headers.set("cookie", cookie);

  let upstream: Response;
  try {
    upstream = await fetch(new URL(request.nextUrl.pathname + request.nextUrl.search, base), {
      method: request.method,
      headers,
      body: request.body,
      duplex: "half",
      redirect: "manual",
      cache: "no-store",
      signal: AbortSignal.any([request.signal, AbortSignal.timeout(20_000)]),
    } as RequestInit & { duplex: "half" });
  } catch (error) {
    return unavailable(error instanceof Error ? error.name : "unknown error");
  }
  const out = new Headers();
  for (const name of RESPONSE_HEADERS) {
    const value = upstream.headers.get(name);
    if (value !== null) out.set(name, value);
  }
  for (const value of upstream.headers.getSetCookie()) out.append("set-cookie", value);
  return new Response(upstream.body, { status: upstream.status, headers: out });
}

function unavailable(reason: string): Response {
  const id = crypto.randomUUID();
  console.error(JSON.stringify({ level: "ERROR", msg: "api unreachable", service: "web", request_id: id, reason }));
  return Response.json(
    { error: { code: "unavailable", message: "the API is not reachable; retry with the same Idempotency-Key", request_id: id } },
    { status: 503, headers: { "retry-after": "2", "cache-control": "no-store" } },
  );
}

export { forward as GET, forward as POST, forward as PATCH, forward as DELETE };
