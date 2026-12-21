// External link validation and host presentation mode for sandboxed boards.

export const maxBoardLinkLength = 4096;

const controlChars = /[\x00-\x1f\x7f]/;

export function parseExternalBoardURL(raw: unknown): string | null {
  if (typeof raw !== "string" || controlChars.test(raw)) {
    return null;
  }
  const trimmed = raw.trim();
  if (!trimmed || trimmed.length > maxBoardLinkLength || !/^https?:\/\//i.test(trimmed)) {
    return null;
  }
  // Reject any userinfo delimiter in the authority (including empty "https://@host/").
  const afterScheme = trimmed.slice(trimmed.indexOf("://") + 3);
  const authorityEnd = afterScheme.search(/[/?#]/);
  const authority = authorityEnd === -1 ? afterScheme : afterScheme.slice(0, authorityEnd);
  if (authority.includes("@")) {
    return null;
  }
  try {
    const parsed = new URL(trimmed);
    if ((parsed.protocol !== "http:" && parsed.protocol !== "https:") || !parsed.hostname) {
      return null;
    }
    if (parsed.username !== "" || parsed.password !== "" || parsed.href.length > maxBoardLinkLength) {
      return null;
    }
    return parsed.href;
  } catch {
    return null;
  }
}

export function displayBoardLink(url: string): { host: string; rest: string } {
  const u = new URL(url);
  const rest = `${u.pathname === "/" && !u.search && !u.hash ? "" : u.pathname}${u.search}${u.hash}`;
  return { host: u.host, rest };
}

export const boardLinkHost: { mode: "desktop" | "web" } = { mode: "desktop" };
