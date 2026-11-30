// Image thumbnails and file tiles (API-5 attachments) and artifact cards
// (API-7) in the transcript. Every image and video reserves a 16:10 box until its natural size
// is known; a click opens the lightbox. Artifact videos never
// autoplay and only one plays.

import { useEffect, useRef, useState } from "preact/hooks";
import { Button, Tooltip } from "../ui";
import { RevealArtifact } from "./bridge";
import type { Artifact, ArtifactsProps, AttachmentProps } from "../transcript/step";
import { size } from "../transcript/step";
import { openLightbox, type LightboxItem } from "./lightbox";
import { FileTile } from "./file";
import { artifactURL, attachmentURL, probe } from "./url";
import { track } from "./video";

/** boxStyle sizes a media box to its natural dimensions once they are known. */
type Box = Record<string, string> | undefined;

export function boxStyle(w: number, h: number): Box {
  return w > 0 && h > 0 ? { "--ar": `${w} / ${h}`, "--nw": `${w}px` } : undefined;
}

function Image({ src, item, onError }: { src: string; item: LightboxItem; onError?: () => void }) {
  const [box, setBox] = useState<Box>(undefined);
  return (
    <Tooltip text={`${item.label} · ${size(item.bytes)}`}>
      <button type="button" class="media-thumb" style={box} data-lightbox={JSON.stringify(item)} aria-label={item.label} onClick={(e) => openLightbox(e.currentTarget)}>
        <img
          src={src}
          alt={item.label}
          loading="lazy"
          onLoad={(e) => setBox(boxStyle(e.currentTarget.naturalWidth, e.currentTarget.naturalHeight))}
          onError={onError}
        />
      </button>
    </Tooltip>
  );
}

export function Thumbnail({ profileId, conversationId, messageId, attachment, label: fallback }: AttachmentProps) {
  if (attachment.kind === "file") {
    const src = attachmentURL(profileId, conversationId, messageId, attachment.index);
    const ref = { messageId, index: attachment.index };
    return <FileTile file={{ profileId, conversationId, name: attachment.name ?? fallback, mime: attachment.mime, bytes: attachment.bytes, ref, src }} />;
  }
  return <ImageThumbnail profileId={profileId} conversationId={conversationId} messageId={messageId} attachment={attachment} label={attachment.name ?? fallback} />;
}

function ImageThumbnail({ profileId, conversationId, messageId, attachment, label }: AttachmentProps) {
  const src = attachmentURL(profileId, conversationId, messageId, attachment.index);
  const [failed, setFailed] = useState(false);
  if (failed) {
    return <span class="media-missing">{label} · Image unavailable</span>;
  }
  return <Image src={src} item={{ src, label, mime: attachment.mime, bytes: attachment.bytes }} onError={() => setFailed(true)} />;
}

const unavailable = "Artifact unavailable";

function ArtifactCard({ profileId, artifact }: { profileId: string; artifact: Artifact }) {
  const src = artifactURL(profileId, artifact.id);
  const [problem, setProblem] = useState<"" | "gone" | "unplayable">(artifact.evicted ? "gone" : "");
  const [duration, setDuration] = useState<number | null>(null);
  const [box, setBox] = useState<Box>(undefined);
  const [revealError, setRevealError] = useState("");
  const video = useRef<HTMLVideoElement>(null);
  const isVideo = artifact.mime.startsWith("video/");
  useEffect(() => (video.current ? track(video.current) : undefined), [problem]);
  const failed = async () => setProblem((await probe(src)) === 410 ? "gone" : "unplayable");
  const reveal = () =>
    RevealArtifact(profileId, artifact.id).then(
      () => setRevealError(""),
      (err: { message?: string }) => setRevealError(err.message ?? String(err)),
    );
  const meta = [artifact.name, size(artifact.bytes), duration !== null && Number.isFinite(duration) ? clock(duration) : ""].filter(Boolean).join(" · ");
  return (
    <figure class="artifact-card" data-artifact={artifact.id}>
      {problem === "gone" && <p class="media-missing">{unavailable}</p>}
      {problem === "unplayable" && (
        <p class="media-missing">
          {isVideo ? "This video cannot play here" : "This image cannot be shown here"}{" "}
          <Button variant="ghost" size="sm" onClick={() => void reveal()}>
            Show in Finder
          </Button>
          {revealError && <span class="error"> {revealError}</span>}
        </p>
      )}
      {!problem &&
        (isVideo ? (
          <video
            ref={video}
            src={src}
            style={box}
            controls
            playsInline
            preload="metadata"
            onLoadedMetadata={(e) => {
              const v = e.currentTarget as HTMLVideoElement;
              setDuration(v.duration);
              setBox(boxStyle(v.videoWidth, v.videoHeight));
            }}
            onError={() => void failed()}
          />
        ) : (
          <Image src={src} item={{ src, label: artifact.name, mime: artifact.mime, bytes: artifact.bytes }} onError={() => void failed()} />
        ))}
      <figcaption>
        <span class="artifact-meta">{meta}</span>
        <span class="artifact-label">Artifact · playback only</span>
        {artifact.caption && <span class="artifact-caption">{artifact.caption}</span>}
      </figcaption>
    </figure>
  );
}

function clock(seconds: number): string {
  const s = Math.round(seconds);
  return `${Math.floor(s / 60)}:${String(s % 60).padStart(2, "0")}`;
}

export function ArtifactCards({ profileId, artifacts }: ArtifactsProps) {
  return (
    <div class="artifacts">
      {artifacts.map((a) => (
        <ArtifactCard key={a.id} profileId={profileId} artifact={a} />
      ))}
    </div>
  );
}
