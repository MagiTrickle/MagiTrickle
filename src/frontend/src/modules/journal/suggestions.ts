/** Rule patterns worth offering for a domain: the name itself and its parents down to two labels. */
export function domainSuggestions(names: string[]): string[] {
  const result: string[] = [];
  for (const raw of names) {
    const name = raw.trim().toLowerCase().replace(/\.$/, "");
    if (!name) continue;
    const labels = name.split(".");
    const last = Math.max(0, labels.length - 2);
    for (let i = 0; i <= last; i++) {
      const candidate = labels.slice(i).join(".");
      if (!result.includes(candidate)) result.push(candidate);
    }
  }
  return result;
}

/** Turns a suggested domain into a pattern for the chosen rule type. */
export function patternFor(type: string, domain: string): string {
  return type === "wildcard" ? `*${domain}` : domain;
}

/** Inverse of patternFor: the domain a pattern of a given type was built from. */
export function domainOf(type: string, pattern: string): string {
  return type === "wildcard" && pattern.startsWith("*") ? pattern.slice(1) : pattern;
}
