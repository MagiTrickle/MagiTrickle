const timeFormatter = new Intl.DateTimeFormat("ru-RU", {
  hour: "2-digit",
  minute: "2-digit",
  second: "2-digit",
  hour12: false,
});

export const formatTime = (time: number) => timeFormatter.format(time);

/** "192.168.1.10:53124" → "192.168.1.10", "[fe80::1]:53" → "fe80::1". */
export function clientHost(client: string) {
  const bracketed = /^\[(.+)\](?::\d+)?$/.exec(client);
  if (bracketed) return bracketed[1];
  const colon = client.lastIndexOf(":");
  // A bare IPv6 address has several colons and no port to strip.
  return colon > 0 && client.indexOf(":") === colon ? client.slice(0, colon) : client;
}
