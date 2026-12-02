export type SSEMessage = {
  id?: string;
  event: string;
  data: string;
};

/** Incremental Server-Sent Events parser: feed it text chunks, get complete messages back. */
export class SSEParser {
  #buffer = "";
  #id: string | undefined;
  #event = "";
  #data: string[] = [];

  push(chunk: string): SSEMessage[] {
    this.#buffer += chunk;
    const messages: SSEMessage[] = [];

    let newline: number;
    while ((newline = this.#buffer.search(/\r\n|\r|\n/)) >= 0) {
      const line = this.#buffer.slice(0, newline);
      // A lone "\r" at the end may be the first half of "\r\n" split across chunks.
      if (this.#buffer[newline] === "\r" && newline + 1 === this.#buffer.length) break;
      const skip = this.#buffer.startsWith("\r\n", newline) ? 2 : 1;
      this.#buffer = this.#buffer.slice(newline + skip);

      if (line === "") {
        if (this.#data.length || this.#event) {
          messages.push({
            id: this.#id,
            event: this.#event || "message",
            data: this.#data.join("\n"),
          });
        }
        this.#id = undefined;
        this.#event = "";
        this.#data = [];
        continue;
      }
      if (line.startsWith(":")) continue;

      const colon = line.indexOf(":");
      const field = colon < 0 ? line : line.slice(0, colon);
      let value = colon < 0 ? "" : line.slice(colon + 1);
      if (value.startsWith(" ")) value = value.slice(1);

      switch (field) {
        case "id":
          this.#id = value;
          break;
        case "event":
          this.#event = value;
          break;
        case "data":
          this.#data.push(value);
          break;
      }
    }
    return messages;
  }
}
