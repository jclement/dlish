// The one place that talks HTTP. Unwraps the envelope in docs/api.md and turns every failure,
// including no answer at all, into an ApiError whose message can be shown as it is.
import type { DeletePlan, Error as ErrorBody, KeepPreview, MovePlan } from "./gen/api";
import type { ErrorClass } from "./gen/model";

const BASE = "/api/v1";

/** A failed request. `message` is written for the person using dlish. */
export class ApiError extends Error {
  readonly code: string;
  readonly errorClass: ErrorClass | undefined;
  readonly detail: string | undefined;
  /** What a refused limit would delete now. */
  readonly keep: KeepPreview | undefined;
  /** What a refused deletion comes to now. */
  readonly move: MovePlan | undefined;
  readonly delete: DeletePlan | undefined;

  constructor(body: ErrorBody) {
    super(body.message);
    this.code = body.code;
    this.errorClass = body.class;
    this.detail = body.detail;
    this.keep = body.keep;
    this.move = body.move;
    this.delete = body.delete;
  }
}

export interface Page<T> {
  data: T;
  meta: { total: number; page: number; per_page: number };
}

type Method = "GET" | "POST" | "PUT" | "DELETE";

async function send(
  method: Method,
  path: string,
  body?: BodyInit,
  type?: string,
  signal?: AbortSignal,
): Promise<unknown> {
  let response: Response;
  try {
    response = await fetch(BASE + path, {
      method,
      body,
      headers: type ? { "Content-Type": type } : {},
      signal,
    });
  } catch (error) {
    if (signal?.aborted) throw error;
    throw new ApiError({
      code: "NO_ANSWER",
      message: "dlish is not answering. Check that it is running, then try again.",
    });
  }
  const answer = await response.json().catch(() => null);
  if (response.ok) return answer;
  // Something in between, such as a reverse proxy, may answer without the envelope. It does so with one of
  // these while dlish itself is away.
  throw new ApiError(
    answer?.error ?? {
      code: [502, 503, 504].includes(response.status) ? "NO_ANSWER" : "INTERNAL_ERROR",
      message: `dlish answered with an error (${response.status}). Try again in a moment.`,
    },
  );
}

/** Sends a request and returns its `data`. A body is sent as JSON. The signal gives the request up. */
export async function request<T>(
  method: Method,
  path: string,
  body?: unknown,
  signal?: AbortSignal,
): Promise<T> {
  // The server refuses any change that is not JSON, so requests without a body say so too.
  const isChange = method !== "GET";
  const answer = await send(
    method,
    path,
    body === undefined ? undefined : JSON.stringify(body),
    isChange ? "application/json" : undefined,
    signal,
  );
  return (answer as { data: T } | null)?.data as T;
}

/** Gets one page of a list, with its totals. */
export async function requestPage<T>(path: string): Promise<Page<T>> {
  return (await send("GET", path)) as Page<T>;
}

/** Uploads a cookies file as it is. It is the only request that is not JSON. */
export async function putText<T>(path: string, text: string): Promise<T> {
  return ((await send("PUT", path, text, "text/plain")) as { data: T } | null)?.data as T;
}

/** Tells the server something without caring for the answer. It arrives even if the page is closing. */
export async function tell(method: Method, path: string, body?: unknown): Promise<void> {
  await fetch(BASE + path, {
    method,
    body: body === undefined ? undefined : JSON.stringify(body),
    headers: { "Content-Type": "application/json" },
    keepalive: true,
  }).catch(() => {});
}
