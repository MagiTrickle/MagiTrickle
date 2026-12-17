import { token } from "../data/auth.svelte";
import { t } from "../data/locale.svelte";

import { toast } from "./events";

const viteEnv = (import.meta as ImportMeta & { env?: { DEV?: boolean } }).env;
export const API_BASE = viteEnv?.DEV ? "http://localhost:6969/api/v1" : "/api/v1";

/** Ответ сервера с кодом ошибки; message — тело ответа. */
export class HttpError extends Error {
  constructor(
    readonly status: number,
    message: string,
  ) {
    super(message);
  }
}

export type FetcherOptions = RequestInit & {
  silent?: boolean;
};

export async function fetcher<T>(url: string, options: FetcherOptions = {}): Promise<T> {
  const { silent = false, ...fetchOptions } = options;

  if (token.current) {
    fetchOptions.headers = {
      ...fetchOptions.headers,
      Authorization: `Bearer ${token.current}`,
    };
  }

  try {
    const res = await fetch(`${API_BASE}${url}`, fetchOptions);

    if (res.status === 401 || res.status === 403) {
      token.reset();
      throw new Error("Unauthorized");
    }

    if (!res.ok || res.status < 200 || res.status > 299) {
      throw new HttpError(res.status, res.body ? await res.text() : res.statusText);
    }
    return (await res.json()) as T;
  } catch (e) {
    console.error("Fetch error:", e);

    if (!silent && (e as Error).message !== "Unauthorized") {
      let errorMessage = t("Request failed");
      try {
        const resBody = JSON.parse((e as Error).message);
        if (resBody?.error) {
          errorMessage = `${errorMessage}: ${resBody.error}`;
        }
      } catch {}
      toast.error(errorMessage);
    }
    throw e;
  }
}

fetcher.get = <T>(url: string, options?: FetcherOptions) =>
  fetcher<T>(url, {
    ...options,
    method: "GET",
  });

fetcher.post = <T>(url: string, body: any, options?: FetcherOptions) =>
  fetcher<T>(url, {
    ...options,
    method: "POST",
    headers: { "Content-Type": "application/json", ...options?.headers },
    body: JSON.stringify(body),
  });

fetcher.put = <T>(url: string, body: any, options?: FetcherOptions) =>
  fetcher<T>(url, {
    ...options,
    method: "PUT",
    headers: { "Content-Type": "application/json", ...options?.headers },
    body: JSON.stringify(body),
  });

fetcher.patch = <T>(url: string, body: any, options?: FetcherOptions) =>
  fetcher<T>(url, {
    ...options,
    method: "PATCH",
    headers: { "Content-Type": "application/json", ...options?.headers },
    body: JSON.stringify(body),
  });

fetcher.delete = <T>(url: string, options?: FetcherOptions) =>
  fetcher<T>(url, {
    ...options,
    method: "DELETE",
  });
