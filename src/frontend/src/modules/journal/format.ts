const formatters = new Map<string, Intl.DateTimeFormat>();

function getTimeFormatter(locale: string) {
  let formatter = formatters.get(locale);
  if (!formatter) {
    formatter = new Intl.DateTimeFormat(locale, {
      hour: "2-digit",
      minute: "2-digit",
      second: "2-digit",
      hour12: false,
    });
    formatters.set(locale, formatter);
  }
  return formatter;
}

export const formatTime = (time: number, locale = "en") =>
  getTimeFormatter(locale === "ru" ? "ru-RU" : locale).format(time);

/** "192.168.1.10:53124" → "192.168.1.10", "[fe80::1]:53" → "fe80::1". */
export function clientHost(client: string) {
  const bracketed = /^\[(.+)\](?::\d+)?$/.exec(client);
  if (bracketed) return bracketed[1];
  const colon = client.lastIndexOf(":");
  // A bare IPv6 address has several colons and no port to strip.
  return colon > 0 && client.indexOf(":") === colon ? client.slice(0, colon) : client;
}
