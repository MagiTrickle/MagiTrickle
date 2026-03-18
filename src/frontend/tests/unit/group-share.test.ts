import assert from "node:assert";
import { describe, it } from "node:test";

import { installSvelteRunesMocks } from "../mocks/setup-svelte-runes";
import type { Group } from "../../src/types";

installSvelteRunesMocks();

const { encodeGroupShare, decodeGroupShare } = await import("../../src/utils/group-share");
const { interfaces } = await import("../../src/data/interfaces.svelte");

const SHARE_MAGIC = [0x4d, 0x47, 0x53, 0x01] as const;

const toBase64Url = (bytes: number[]) =>
  btoa(String.fromCharCode(...bytes))
    .replace(/\+/g, "-")
    .replace(/\//g, "_")
    .replace(/=+$/g, "");

const fromBase64Url = (value: string) => {
  const normalized = value.replace(/-/g, "+").replace(/_/g, "/");
  const padded = normalized + "===".slice((normalized.length + 3) % 4);
  const binary = atob(padded);
  return Array.from(binary, (char) => char.charCodeAt(0));
};

const writeAsciiString = (value: string, out: number[]) => {
  out.push(value.length);
  for (let i = 0; i < value.length; i++) {
    out.push(value.charCodeAt(i));
  }
};

const makeGroup = (): Group => ({
  id: "deadbeef",
  name: "shared group",
  color: "#123456",
  interface: "all",
  enable: true,
  rules: [
    {
      id: "11111111",
      enable: true,
      name: "domain rule",
      rule: "example.com",
      type: "domain",
    },
    {
      id: "22222222",
      enable: false,
      name: "subnet rule",
      rule: "10.0.0.0/8",
      type: "subnet",
    },
  ],
});

describe("Group Share", () => {
  it("round-trips groups and preserves rule types", () => {
    interfaces.list = ["all"];
    const group = makeGroup();

    const decoded = decodeGroupShare(encodeGroupShare(group));

    assert.strictEqual(decoded.name, group.name);
    assert.strictEqual(decoded.color, group.color);
    assert.strictEqual(decoded.interface, group.interface);
    assert.strictEqual(decoded.enable, group.enable);
    assert.deepStrictEqual(
      decoded.rules.map((rule) => ({
        enable: rule.enable,
        name: rule.name,
        rule: rule.rule,
        type: rule.type,
      })),
      group.rules.map((rule) => ({
        enable: rule.enable,
        name: rule.name,
        rule: rule.rule,
        type: rule.type,
      })),
    );
  });

  it("rejects random base64url blobs", () => {
    interfaces.list = ["all"];
    assert.throws(() => decodeGroupShare("AAAAAA"));
  });

  it("rejects payloads with unknown rule types", () => {
    interfaces.list = ["all"];

    const bytes = [...SHARE_MAGIC, 0x01];
    writeAsciiString("#123456", bytes);
    writeAsciiString("all", bytes);
    bytes.push(0x01);
    bytes.push(0x01);
    writeAsciiString("future", bytes);
    writeAsciiString("example.com", bytes);

    assert.throws(() => decodeGroupShare(toBase64Url(bytes)));
  });

  it("rejects payloads with trailing bytes", () => {
    interfaces.list = ["all"];
    const bytes = fromBase64Url(encodeGroupShare(makeGroup()));
    bytes.push(0x00);

    assert.throws(() => decodeGroupShare(toBase64Url(bytes)));
  });
});
