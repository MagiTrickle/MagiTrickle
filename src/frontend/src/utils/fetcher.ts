import { t } from "../data/locale.svelte";
import { API_BASE } from "./api";
import { authCredentials, getAuthHeader, markUnauthorized } from "./auth.svelte";
import { toast } from "./events";

export class AuthError extends Error {}

// TODO: proper error handling
export async function fetcher<T>(...args: any[]): Promise<T> {
  const url = args.shift();
  const options = args[0] ?? {};
  const headers = new Headers(options.headers ?? {});
  const authHeader = getAuthHeader();
  if (authHeader) {
    headers.set("Authorization", authHeader);
  }
  options.headers = headers;

  try {
    const res = await fetch(`${API_BASE}${url}`, options);
    if (!res.ok || res.status < 200 || res.status > 299) {
      if (res.status === 401) {
        const hasCredentials =
          authCredentials.current.username.length > 0 && authCredentials.current.password.length > 0;
        markUnauthorized(hasCredentials ? "invalid" : "required");
        throw new AuthError("unauthorized");
      }
      if (res.body) {
        throw new Error(await res.text());
      } else {
        throw new Error(res.statusText);
      }
    }
    return (await res.json()) as T;
  } catch (e) {
    if (!(e instanceof AuthError)) {
      console.error("Fetch error:", e);
      toast.error(t("Request failed"));
    }
    throw e;
  }
}

fetcher.get = <T>(url: string) =>
  fetcher<T>(url, {
    method: "GET",
  });

fetcher.post = <T>(url: string, body: any) =>
  fetcher<T>(url, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(body),
  });

fetcher.put = <T>(url: string, body: any) =>
  fetcher<T>(url, {
    method: "PUT",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(body),
  });

fetcher.delete = <T>(url: string) =>
  fetcher<T>(url, {
    method: "DELETE",
  });
