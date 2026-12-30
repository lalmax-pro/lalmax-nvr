// Never attach the dashboard login to a separately advertised media server.
export function isAppMediaURL(url: string): boolean {
  try {
    const target = new URL(url, location.href);
    if (target.protocol === 'ws:') target.protocol = 'http:';
    if (target.protocol === 'wss:') target.protocol = 'https:';
    return target.origin === location.origin;
  } catch {
    return false;
  }
}
