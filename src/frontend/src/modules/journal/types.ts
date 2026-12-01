export type JournalAnswer = {
  name: string;
  type: string;
  value: string;
  ttl: number;
};

export type JournalMatch = {
  kind: "group" | "subscription";
  id: string;
  name: string;
  ruleId: string;
  ruleType: string;
  rule: string;
  /** Name from the answer that matched the rule (the query itself or a CNAME). */
  domain: string;
};

export type JournalEntry = {
  id: number;
  time: number;
  client: string;
  network: string;
  name: string;
  type: string;
  rcode: string;
  answers: JournalAnswer[];
  droppedAAAA?: boolean;
  /** Matched rule sets in the order they are applied: the last one wins. */
  matches: JournalMatch[];
};

export type JournalHello = {
  size: number;
  resumed: boolean;
};
