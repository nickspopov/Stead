// The first message of a conversation that the start screen just created: its
// composer takes it over and sends it like a typed one (composer.tsx), so a lost
// answer, a pause or a reload is handled in one place.

import { signal } from "@preact/signals";

export const firstMessage = signal<{ profileId: string; conversationId: string; text: string } | null>(null);
