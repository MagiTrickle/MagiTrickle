import { deepStrictEqual, strictEqual } from "node:assert";
import { describe, it } from "node:test";

import { clientHost } from "../../src/modules/journal/format";
import { SSEParser } from "../../src/modules/journal/sse";
import { domainOf, domainSuggestions, patternFor } from "../../src/modules/journal/suggestions";

describe("SSE parser", () => {
  it("parses events split across chunks", () => {
    const parser = new SSEParser();
    deepStrictEqual(parser.push('event: hello\ndata: {"size":1'), []);
    deepStrictEqual(parser.push("0}\n\nid: ab:1\nevent: entry\n"), [
      { id: undefined, event: "hello", data: '{"size":10}' },
    ]);
    deepStrictEqual(parser.push("data: x\n\n"), [{ id: "ab:1", event: "entry", data: "x" }]);
  });

  it("ignores comments and handles CRLF split between chunks", () => {
    const parser = new SSEParser();
    deepStrictEqual(parser.push(": ping\r\n\r\ndata: a\r"), []);
    deepStrictEqual(parser.push("\ndata: b\r\n\r\n"), [
      { id: undefined, event: "message", data: "a\nb" },
    ]);
  });
});

describe("Journal rule suggestions", () => {
  it("offers the name and its parents down to two labels", () => {
    deepStrictEqual(domainSuggestions(["a.b.example.com", "edge.cdn.net", "example.com"]), [
      "a.b.example.com",
      "b.example.com",
      "example.com",
      "edge.cdn.net",
      "cdn.net",
    ]);
    deepStrictEqual(domainSuggestions(["localhost."]), ["localhost"]);
  });

  it("converts between domains and patterns", () => {
    strictEqual(patternFor("wildcard", "google.com"), "*google.com");
    strictEqual(patternFor("namespace", "google.com"), "google.com");
    strictEqual(domainOf("wildcard", "*google.com"), "google.com");
    strictEqual(domainOf("domain", "google.com"), "google.com");
  });
});

describe("Journal client address", () => {
  it("strips the port", () => {
    strictEqual(clientHost("192.168.1.10:53124"), "192.168.1.10");
    strictEqual(clientHost("[fe80::1]:53"), "fe80::1");
    strictEqual(clientHost("fe80::1"), "fe80::1");
    strictEqual(clientHost(""), "");
  });
});
