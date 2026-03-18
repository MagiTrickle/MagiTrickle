import {
  array,
  boolean,
  fallback,
  length,
  number,
  object,
  optional,
  parse,
  pipe,
  regex,
  string,
  type InferOutput,
} from "valibot";

import { randomId } from "./utils/defaults";

declare global {
  interface WindowEventMap {
    overlay: CustomEvent<{
      content: string;
      type: "show" | "hide";
    }>;

    toast: CustomEvent<{
      content: string;
      type: "info" | "success" | "error" | "warning";
    }>;
  }
}

export function parseConfig(json: string): Config {
  return parse(ConfigSchema, JSON.parse(json));
}

export const RuleSchema = object({
  enable: fallback(boolean(), true),
  id: fallback(pipe(string(), length(8), regex(/^[0-9a-f]{8}/)), randomId()),
  name: fallback(string(), ""),
  rule: string(),
  type: fallback(string(), "namespace"),
});
export type Rule = InferOutput<typeof RuleSchema>;

export const GroupSchema = object({
  id: fallback(pipe(string(), length(8), regex(/^[0-9a-f]{8}/)), randomId()),
  name: fallback(string(), ""),
  color: fallback(optional(string()), "#ffffff"),
  interface: string(),
  enable: fallback(boolean(), true),
  rules: array(RuleSchema),
});
export type Group = InferOutput<typeof GroupSchema>;

export const SubscriptionRuleSchema = object({
  enable: fallback(boolean(), true),
  id: fallback(pipe(string(), length(8), regex(/^[0-9a-f]{8}/)), randomId()),
  rule: string(),
  type: fallback(string(), "namespace"),
});
export type SubscriptionRule = InferOutput<typeof SubscriptionRuleSchema>;

export const SubscriptionSchema = object({
  id: fallback(pipe(string(), length(8), regex(/^[0-9a-f]{8}/)), randomId()),
  name: fallback(string(), ""),
  interface: string(),
  enable: fallback(boolean(), true),
  rules: array(SubscriptionRuleSchema),
  url: string(),
  last_update: fallback(optional(number()), 0),
  interval: fallback(optional(number()), 86400),
});
export type Subscription = InferOutput<typeof SubscriptionSchema>;

export const ConfigSchema = object({
  groups: fallback(optional(array(GroupSchema)), []),
  subscriptions: fallback(optional(array(SubscriptionSchema)), []),
});
export type Config = InferOutput<typeof ConfigSchema>;

export const RULE_TYPES = [
  { value: "namespace", label: "Namespace" },
  { value: "wildcard", label: "Wildcard" },
  { value: "regex", label: "Regex" },
  { value: "domain", label: "Domain" },
  { value: "subnet", label: "IPv4 subnet" },
  { value: "subnet6", label: "IPv6 subnet" },
];

export type InterfaceInfo = {
  id: string;
  friendlyId?: string;
};

export type Interfaces = {
  interfaces: InterfaceInfo[];
};
