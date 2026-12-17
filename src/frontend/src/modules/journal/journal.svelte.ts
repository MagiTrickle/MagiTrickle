import { token } from "../../data/auth.svelte";

import { API_BASE } from "../../utils/fetcher";
import { SSEParser } from "./sse";
import type { JournalEntry, JournalHello } from "./types";

export type JournalStatus = "idle" | "connecting" | "live" | "reconnecting" | "disabled" | "busy";
export type MatchFilter = "all" | "matched" | "unmatched";

const RECONNECT_MIN_MS = 1000;
const RECONNECT_MAX_MS = 15000;
const RENDER_STEP = 200;

export const winnerOf = (entry: JournalEntry) => entry.matches.at(-1);

export function entryMatchesQuery(entry: JournalEntry, query: string) {
  if (!query) return true;
  if (entry.name.toLowerCase().includes(query)) return true;
  if (entry.client.toLowerCase().includes(query)) return true;
  if (entry.answers.some((answer) => answer.value.toLowerCase().includes(query))) return true;
  return entry.matches.some(
    (match) => match.name.toLowerCase().includes(query) || match.rule.toLowerCase().includes(query),
  );
}

/**
 * Live DNS journal fed by the backend's SSE stream.
 *
 * EventSource cannot send the Authorization header, so the stream is read with fetch.
 * The connection is held only while `wanted` is set (journal tab open and page visible):
 * browsers allow few connections per host over HTTP/1.1, and idle streams in background
 * tabs would starve the rest of the UI. On reconnect, Last-Event-ID resumes the stream.
 */
export class JournalStore {
  /** Newest first. */
  entries = $state.raw<JournalEntry[]>([]);
  /** Entries that arrived while the list was held (paused or scrolled away), newest first. */
  pending = $state.raw<JournalEntry[]>([]);
  status = $state<JournalStatus>("idle");
  capacity = $state(0);

  paused = $state(false);
  /** The user scrolled down the list: new rows must not push what they are reading. */
  scrolledAway = $state(false);
  held = $derived(this.paused || this.scrolledAway);

  search = $state("");
  matchFilter = $state<MatchFilter>("all");
  expanded = $state<Record<number, boolean>>({});
  renderLimit = $state(RENDER_STEP);

  #query = $derived(this.search.trim().toLowerCase());
  filtered = $derived.by(() => {
    const query = this.#query;
    const filter = this.matchFilter;
    if (!query && filter === "all") return this.entries;
    return this.entries.filter((entry) => {
      if (filter === "matched" && !entry.matches.length) return false;
      if (filter === "unmatched" && entry.matches.length) return false;
      return entryMatchesQuery(entry, query);
    });
  });
  visible = $derived(this.filtered.slice(0, this.renderLimit));

  #wanted = false;
  #connectedOnce = false;
  #abort: AbortController | null = null;
  #lastEventId = "";
  #retryDelay = RECONNECT_MIN_MS;
  #retryTimer: number | null = null;
  #incoming: JournalEntry[] = [];
  #flushScheduled = false;

  /** Connects or disconnects; safe to call repeatedly with the same value. */
  setWanted(wanted: boolean) {
    if (this.#wanted === wanted) return;
    this.#wanted = wanted;
    if (wanted) {
      this.#retryDelay = RECONNECT_MIN_MS;
      void this.#connect();
    } else {
      this.#disconnect();
      this.status = "idle";
    }
  }

  destroy() {
    this.setWanted(false);
  }

  togglePaused() {
    this.paused = !this.paused;
    if (!this.held) this.releasePending();
  }

  setScrolledAway(value: boolean) {
    if (this.scrolledAway === value) return;
    this.scrolledAway = value;
    if (!this.held) this.releasePending();
  }

  releasePending() {
    if (!this.pending.length) return;
    this.entries = this.#trim([...this.pending, ...this.entries]);
    this.pending = [];
  }

  /** Clears the list in this tab only; the server keeps its buffer. */
  clear() {
    this.entries = [];
    this.pending = [];
    this.expanded = {};
    this.renderLimit = RENDER_STEP;
  }

  toggleExpanded(id: number) {
    this.expanded[id] = !this.expanded[id];
  }

  showMore() {
    this.renderLimit += RENDER_STEP;
  }

  #trim(list: JournalEntry[]) {
    return this.capacity > 0 && list.length > this.capacity ? list.slice(0, this.capacity) : list;
  }

  #disconnect() {
    if (this.#retryTimer !== null) {
      clearTimeout(this.#retryTimer);
      this.#retryTimer = null;
    }
    this.#abort?.abort();
    this.#abort = null;
  }

  #scheduleReconnect() {
    if (!this.#wanted || this.#retryTimer !== null) return;
    // "disabled" and "busy" stay on screen while retrying: the server's answer is not going to change soon.
    if (this.status === "live" || (this.status === "connecting" && this.#connectedOnce)) {
      this.status = "reconnecting";
    }
    const delay = this.#retryDelay;
    this.#retryDelay = Math.min(this.#retryDelay * 2, RECONNECT_MAX_MS);
    this.#retryTimer = window.setTimeout(() => {
      this.#retryTimer = null;
      void this.#connect();
    }, delay);
  }

  async #connect() {
    this.#disconnect();
    const abort = new AbortController();
    this.#abort = abort;
    if (this.status !== "reconnecting") this.status = "connecting";

    const headers: Record<string, string> = { Accept: "text/event-stream" };
    if (token.current) headers.Authorization = `Bearer ${token.current}`;
    if (this.#lastEventId) headers["Last-Event-ID"] = this.#lastEventId;

    try {
      const res = await fetch(`${API_BASE}/dns/journal`, {
        headers,
        signal: abort.signal,
        cache: "no-store",
      });
      if (res.status === 401 || res.status === 403) {
        token.reset();
        return;
      }
      if (res.status === 429) {
        this.status = "busy";
        throw new Error("too many journal connections");
      }
      if (!res.ok || !res.body) throw new Error(`journal stream: HTTP ${res.status}`);

      const reader = res.body.pipeThrough(new TextDecoderStream()).getReader();
      const parser = new SSEParser();
      for (;;) {
        const { value, done } = await reader.read();
        if (done) break;
        for (const message of parser.push(value)) {
          this.#handle(message.event, message.data, message.id);
        }
      }
      throw new Error("journal stream closed");
    } catch (error) {
      if (abort.signal.aborted) return;
      console.warn("DNS journal:", error);
      this.#scheduleReconnect();
    }
  }

  #handle(event: string, data: string, id: string | undefined) {
    if (event === "hello") {
      const hello = JSON.parse(data) as JournalHello;
      this.capacity = hello.size;
      if (!hello.resumed) {
        // A fresh stream replays the whole server buffer: drop what we have to avoid duplicates.
        this.#incoming = [];
        this.entries = [];
        this.pending = [];
        this.expanded = {};
      }
      if (hello.size > 0) this.#connectedOnce = true;
      this.status = hello.size > 0 ? "live" : "disabled";
      this.#retryDelay = RECONNECT_MIN_MS;
      return;
    }
    if (event !== "entry") return;
    if (id) this.#lastEventId = id;
    this.#incoming.push(JSON.parse(data) as JournalEntry);
    this.#scheduleFlush();
  }

  /** Batches entries per frame: a burst of DNS answers must not re-render the list per message. */
  #scheduleFlush() {
    if (this.#flushScheduled) return;
    this.#flushScheduled = true;
    const flush = () => {
      this.#flushScheduled = false;
      if (!this.#incoming.length) return;
      const batch = this.#incoming.reverse();
      this.#incoming = [];
      if (this.held) {
        this.pending = this.#trim([...batch, ...this.pending]);
      } else {
        this.entries = this.#trim([...batch, ...this.entries]);
      }
    };
    // rAF does not fire in background tabs; the stream is closed there anyway, but don't rely on it.
    if (typeof document !== "undefined" && document.visibilityState === "visible") {
      requestAnimationFrame(flush);
    } else {
      setTimeout(flush, 0);
    }
  }
}
