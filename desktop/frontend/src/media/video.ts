// One video plays at a time; playback pauses when a card leaves the viewport
// and on a profile switch (spec §3.1 Media). No autoplay anywhere.

const videos = new Set<HTMLVideoElement>();
let observer: IntersectionObserver | null = null;

function viewport(): IntersectionObserver | null {
  if (!observer && typeof IntersectionObserver !== "undefined") {
    observer = new IntersectionObserver((entries) => {
      for (const e of entries) {
        if (!e.isIntersecting) {
          (e.target as HTMLVideoElement).pause();
        }
      }
    });
  }
  return observer;
}

function onPlay(e: Event) {
  for (const v of videos) {
    if (v !== e.target) {
      v.pause();
    }
  }
}

/** track registers a mounted video; the returned function unregisters it. */
export function track(video: HTMLVideoElement): () => void {
  videos.add(video);
  video.addEventListener("play", onPlay);
  viewport()?.observe(video);
  return () => {
    videos.delete(video);
    video.removeEventListener("play", onPlay);
    observer?.unobserve(video);
  };
}

export function pauseAll(): void {
  for (const v of videos) {
    v.pause();
  }
}
