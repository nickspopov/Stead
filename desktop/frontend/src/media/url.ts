// Media URLs of the desktop media handler (desktop/media.go). The connection
// generation is part of the path, so a URL of an earlier attach answers 404
// and media is never mixed across homes.

import { generation } from "../bridge/events";

/** mediaRoot is the URL prefix of one profile's byte routes; the web page points it at the HTTP API (src/web/main.ts). */
export const mediaRoot = { of: (profileId: string) => `/media/${generation.value}/${encodeURIComponent(profileId)}` };

export function attachmentURL(profileId: string, conversationId: string, messageId: number, index: number): string {
  return `${mediaRoot.of(profileId)}/conversations/${encodeURIComponent(conversationId)}/messages/${messageId}/attachments/${index}`;
}

/** stagedURL is an owner file staged for the composer, before it is sent. */
export function stagedURL(profileId: string, conversationId: string, attachmentId: string): string {
  return `${mediaRoot.of(profileId)}/conversations/${encodeURIComponent(conversationId)}/attachments/${encodeURIComponent(attachmentId)}`;
}

export function artifactURL(profileId: string, artifactId: number): string {
  return `${mediaRoot.of(profileId)}/artifacts/${artifactId}`;
}

/**
 * probe asks for one byte of a media URL that failed to load: 410 means the
 * artifact was evicted or its file is missing; anything else is reported as is.
 */
export async function probe(url: string): Promise<number> {
  try {
    return (await fetch(url, { headers: { Range: "bytes=0-0" } })).status;
  } catch {
    return 0;
  }
}
