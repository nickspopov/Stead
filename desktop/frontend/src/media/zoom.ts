// Pure geometry of the image lightbox: an image of natural size `img` drawn at
// scale `s` with its top-left corner at (x, y) inside a stage of size `stage`.
// Every function returns a clamped view: an image smaller than the stage is
// centred on that axis, a larger one never leaves a gap at an edge.

export interface Size {
  w: number;
  h: number;
}

export interface View {
  s: number;
  x: number;
  y: number;
}

/** fitScale shows the whole image inside the stage less `pad` on each side, never above 100 %. */
export function fitScale(img: Size, stage: Size, pad = 0): number {
  const w = stage.w - 2 * pad;
  const h = stage.h - 2 * pad;
  if (img.w <= 0 || img.h <= 0 || w <= 0 || h <= 0) {
    return 1;
  }
  return Math.min(1, w / img.w, h / img.h);
}

/** maxScale allows 800 %, or more for a small image, so it can still fill the stage twice over. */
export function maxScale(img: Size, stage: Size): number {
  if (img.w <= 0 || img.h <= 0) {
    return 8;
  }
  return Math.max(8, 2 * Math.max(stage.w / img.w, stage.h / img.h));
}

function axis(offset: number, drawn: number, room: number): number {
  if (drawn <= room) {
    return (room - drawn) / 2;
  }
  return Math.min(0, Math.max(room - drawn, offset));
}

export function clampView(v: View, img: Size, stage: Size): View {
  return { s: v.s, x: axis(v.x, img.w * v.s, stage.w), y: axis(v.y, img.h * v.s, stage.h) };
}

/** fitView is the centred view at the fit scale. */
export function fitView(img: Size, stage: Size, pad = 0): View {
  return clampView({ s: fitScale(img, stage, pad), x: 0, y: 0 }, img, stage);
}

/**
 * zoomAt scales to `s` (bounded by the fit scale and maxScale) and keeps the
 * image point under the stage point (px, py) where it is.
 */
export function zoomAt(v: View, s: number, px: number, py: number, img: Size, stage: Size, pad = 0): View {
  const next = Math.min(maxScale(img, stage), Math.max(fitScale(img, stage, pad), s));
  const ix = (px - v.x) / v.s;
  const iy = (py - v.y) / v.s;
  return clampView({ s: next, x: px - ix * next, y: py - iy * next }, img, stage);
}

export function panBy(v: View, dx: number, dy: number, img: Size, stage: Size): View {
  return clampView({ s: v.s, x: v.x + dx, y: v.y + dy }, img, stage);
}

/** clickZoom is the scale a click at fit zooms to: 100 %, or twice the fit when the image already fits at 100 %. */
export function clickZoom(img: Size, stage: Size, pad = 0): number {
  const fit = fitScale(img, stage, pad);
  return fit < 0.98 ? 1 : Math.min(maxScale(img, stage), 2 * fit);
}

/** wheelFactor turns one ctrl-wheel (Chrome's trackpad pinch or ⌃ + mouse wheel) into a scale factor. */
export function wheelFactor(deltaY: number, deltaMode: number): number {
  const px = deltaMode === 1 ? deltaY * 16 : deltaMode === 2 ? deltaY * 400 : deltaY;
  return Math.exp(-Math.max(-50, Math.min(50, px)) * 0.01);
}
