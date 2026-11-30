// The media lightbox (spec §3.1 Media): fit / 100 % / zoom for images, a
// player for an attached video (never autoplayed), previous/next over the
// media of the scope, metadata, Esc closes and returns focus.

import { signal } from "@preact/signals";
import { useEffect, useRef, useState } from "preact/hooks";
import { size } from "../transcript/step";
import { Button, IconButton } from "../ui";
import { track } from "./video";

export interface LightboxItem {
  src: string;
  label: string;
  mime: string;
  bytes: number;
}

interface Open {
  items: LightboxItem[];
  index: number;
  opener: HTMLElement | null;
}

export const lightbox = signal<Open | null>(null);

/**
 * openLightbox shows the image of opener; previous/next walk every thumbnail
 * of the opener's [data-lightbox-scope], else those of the document outside
 * any scope (the transcript, never the unsent composer tray), in reading order.
 */
export function openLightbox(opener: HTMLElement): void {
  const scope = opener.closest("[data-lightbox-scope]");
  const thumbs = Array.from((scope ?? document).querySelectorAll<HTMLElement>("[data-lightbox]")).filter((t) => t.closest("[data-lightbox-scope]") === scope);
  const items = thumbs.map((t) => JSON.parse(t.dataset.lightbox!) as LightboxItem);
  lightbox.value = { items, index: Math.max(0, thumbs.indexOf(opener)), opener };
}

function close() {
  const opener = lightbox.value?.opener;
  lightbox.value = null;
  opener?.focus();
}

type Zoom = "fit" | number;

export function Lightbox() {
  const open = lightbox.value;
  const [zoom, setZoom] = useState<Zoom>("fit");
  const dialog = useRef<HTMLDivElement>(null);
  const index = open?.index ?? 0;
  useEffect(() => setZoom("fit"), [index, open?.items]);
  useEffect(() => {
    if (open) {
      dialog.current?.focus();
    }
  }, [!!open]);
  if (!open) {
    return null;
  }
  const item = open.items[index];
  const go = (step: number) => {
    const n = open.items.length;
    lightbox.value = { ...open, index: (index + step + n) % n };
  };
  const onKey = (e: KeyboardEvent) => {
    if (e.key === "Escape") {
      e.preventDefault();
      e.stopPropagation();
      close();
    } else if (e.key === "ArrowLeft") {
      go(-1);
    } else if (e.key === "ArrowRight") {
      go(1);
    }
  };
  const scale = zoom === "fit" ? undefined : `${zoom * 100}%`;
  const video = item.mime.startsWith("video/");
  return (
    <div class="lightbox" role="dialog" aria-modal="true" aria-label={item.label} tabIndex={-1} ref={dialog} onKeyDown={onKey}>
      <div class="lightbox-bar">
        <span class="lightbox-meta">
          {item.label} · {item.mime} · {size(item.bytes)} · {index + 1} of {open.items.length}
        </span>
        {!video && (
          <>
        <Button variant="ghost" size="sm" aria-pressed={zoom === "fit"} onClick={() => setZoom("fit")}>
          Fit
        </Button>
        <Button variant="ghost" size="sm" aria-pressed={zoom === 1} onClick={() => setZoom(1)}>
          100 %
        </Button>
        <Button variant="ghost" size="sm" onClick={() => setZoom((zoom === "fit" ? 1 : zoom) * 1.5)}>
          Zoom in
        </Button>
        <Button variant="ghost" size="sm" onClick={() => setZoom(Math.max(0.1, (zoom === "fit" ? 1 : zoom) / 1.5))}>
          Zoom out
        </Button>
          </>
        )}
        {open.items.length > 1 && (
          <>
            <IconButton icon="chevronLeft" label="Previous" shortcut="←" onClick={() => go(-1)} />
            <IconButton icon="chevronRight" label="Next" shortcut="→" onClick={() => go(1)} />
          </>
        )}
        <IconButton icon="x" label="Close" shortcut="Esc" onClick={close} />
      </div>
      <div class={zoom === "fit" ? "lightbox-stage fit" : "lightbox-stage"}>
        {video ? (
          <LightboxVideo key={item.src} src={item.src} />
        ) : (
          <img src={item.src} alt={item.label} style={scale ? { width: scale, maxWidth: "none", maxHeight: "none" } : undefined} />
        )}
      </div>
    </div>
  );
}

function LightboxVideo({ src }: { src: string }) {
  const ref = useRef<HTMLVideoElement>(null);
  useEffect(() => (ref.current ? track(ref.current) : undefined), []);
  return <video ref={ref} class="lightbox-video" src={src} controls playsInline preload="metadata" />;
}
