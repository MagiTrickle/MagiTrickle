import { API_BASE } from "./api";
import { persistedState } from "./persisted-state.svelte";

type AuthCredentials = {
  username: string;
  password: string;
};

export type AuthStatus = "unknown" | "authorized" | "unauthorized";
export type AuthFailure = "" | "required" | "invalid" | "error";

export const authState = $state({
  status: "unknown" as AuthStatus,
  checking: false,
  error: "" as AuthFailure,
});

export const authCredentials = persistedState<AuthCredentials>(
  "auth_credentials",
  { username: "", password: "" },
  sessionStorage,
);

const encoder = new TextEncoder();

function toBase64(value: string) {
  const bytes = encoder.encode(value);
  let binary = "";
  for (const byte of bytes) {
    binary += String.fromCharCode(byte);
  }
  return btoa(binary);
}

export function getAuthHeader(creds: AuthCredentials = authCredentials.current): string | null {
  if (!creds.username || !creds.password) {
    return null;
  }
  return `Basic ${toBase64(`${creds.username}:${creds.password}`)}`;
}

export function markUnauthorized(reason: AuthFailure = "required") {
  authState.status = "unauthorized";
  authState.error = reason;
  authCredentials.current = { username: authCredentials.current.username, password: "" };
}

export async function checkAuth(creds?: AuthCredentials): Promise<boolean> {
  const nextCreds = creds ?? authCredentials.current;
  if (!nextCreds.username || !nextCreds.password) {
    markUnauthorized("required");
    return false;
  }

  authState.checking = true;
  authState.error = "";
  try {
    const authHeader = getAuthHeader(nextCreds);
    const res = await fetch(`${API_BASE}/auth/check`, {
      headers: authHeader ? { Authorization: authHeader } : {},
    });
    if (res.ok) {
      authCredentials.current = nextCreds;
      authState.status = "authorized";
      return true;
    }
    if (res.status === 401) {
      markUnauthorized("invalid");
      return false;
    }
    markUnauthorized("error");
    return false;
  } catch {
    markUnauthorized("error");
    return false;
  } finally {
    authState.checking = false;
  }
}
