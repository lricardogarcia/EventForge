import createClient from "openapi-fetch";
import type { components, paths } from "./schema";

export type Schemas = components["schemas"];
export type Role = Schemas["Role"];
export type Delivery = Schemas["Delivery"];
export type DeliveryStatus = Schemas["DeliveryStatus"];
export type Endpoint = Schemas["Endpoint"];

/** Typed client for openapi/eventforge.yaml, always on the page's own origin. */
export const api = createClient<paths>({ baseUrl: "" });

export class ApiError extends Error {
  constructor(
    readonly status: number,
    readonly code: string,
    message: string,
    readonly requestId?: string,
    readonly field?: string,
    readonly reason?: string,
  ) {
    super(message);
  }
}

const friendly: Record<string, string> = {
  rate_limited: "Too many requests. Wait a moment and try again.",
  unavailable: "The service did not confirm the request. Nothing was lost; try again.",
  forbidden: "Your role does not allow this action.",
  not_found: "This item does not exist, or you do not have access to it.",
  internal: "Something went wrong on the server.",
};

/** Resolves with the body of a successful response and throws ApiError otherwise. */
export async function unwrap<T>(call: Promise<{ data?: T; error?: unknown; response: Response }>): Promise<T> {
  let result;
  try {
    result = await call;
  } catch {
    throw new ApiError(0, "network", "The server could not be reached. Check your connection and try again.");
  }
  if (result.response.ok) return result.data as T;
  const e = (result.error as Partial<Schemas["Error"]> | undefined)?.error;
  const detail = e?.details as { field?: string; reason?: string } | undefined;
  const text = e ? (friendly[e.code] ?? sentence(e.message)) : "The server sent an unexpected answer.";
  throw new ApiError(result.response.status, e?.code ?? "unknown", text, e?.request_id, detail?.field, detail?.reason && sentence(detail.reason));
}

function sentence(s: string) {
  return s.charAt(0).toUpperCase() + s.slice(1) + (/[.!?]$/.test(s) ? "" : ".");
}

export const asApiError = (e: unknown) => (e instanceof ApiError ? e : new ApiError(0, "unknown", "Something went wrong in the browser."));
