import { useEffect } from "react";

/*
 * Scrolling by dragging, for a touchscreen that reaches the page as a mouse.
 * The Pi's compositor (labwc) turns touches into mouse events
 * (mouseEmulation="yes" in ~/.config/labwc/rc.xml), so a finger dragged over
 * the page is a mouse drag, and Chromium would select text instead of
 * scrolling. Here a drag with the primary button scrolls the nearest box
 * that can scroll that way and glides on a little after the finger lifts.
 * The click a drag ends in is dropped, so a drag that starts on a button
 * does not press it. Real touch and the mouse wheel scroll natively.
 */

const SLOP = 8; // px a press may wander and still be a tap
const FRICTION = 0.95; // share of the speed kept per 16 ms of glide
const MIN_SPEED = 0.03; // px/ms: the glide stops below this
const SAMPLE_MS = 80; // the release speed is measured over the last 80 ms

type Axis = "x" | "y";
type Sample = { t: number; at: number };

function canScroll(el: Element, axis: Axis) {
  if (el !== document.scrollingElement) {
    const style = getComputedStyle(el);
    const overflow = axis === "y" ? style.overflowY : style.overflowX;
    if (overflow !== "auto" && overflow !== "scroll") return false;
  }
  return axis === "y" ? el.scrollHeight > el.clientHeight + 1 : el.scrollWidth > el.clientWidth + 1;
}

function scrollerOf(start: Element, axis: Axis) {
  for (let el: Element | null = start; el; el = el.parentElement) {
    if (canScroll(el, axis)) return el;
  }
  return null;
}

const position = (el: Element, axis: Axis) => (axis === "y" ? el.scrollTop : el.scrollLeft);
const room = (el: Element, axis: Axis) =>
  axis === "y" ? el.scrollHeight - el.clientHeight : el.scrollWidth - el.clientWidth;

function scrollBy(el: Element, axis: Axis, delta: number) {
  if (axis === "y") el.scrollTop += delta;
  else el.scrollLeft += delta;
}

export function useDragScroll() {
  useEffect(() => {
    let press: { id: number; x: number; y: number; target: Element } | null = null;
    let drag: { el: Element; axis: Axis; last: number; trail: Sample[] } | null = null;
    let glide = 0;
    let dropClick = false;

    const stopGlide = () => {
      cancelAnimationFrame(glide);
      glide = 0;
    };

    const onDown = (e: PointerEvent) => {
      stopGlide();
      dropClick = false;
      press = drag = null;
      if (e.pointerType !== "mouse" || e.button !== 0 || !e.isPrimary) return;
      const target = e.target instanceof Element ? e.target : null;
      // A slider is dragged for its own sake.
      if (!target || target.closest("input, select, textarea")) return;
      press = { id: e.pointerId, x: e.clientX, y: e.clientY, target };
    };

    const onMove = (e: PointerEvent) => {
      if (!press || e.pointerId !== press.id) return;
      if (!(e.buttons & 1)) {
        press = drag = null;
        return;
      }
      if (!drag) {
        const dx = e.clientX - press.x, dy = e.clientY - press.y;
        if (Math.hypot(dx, dy) < SLOP) return;
        const axis: Axis = Math.abs(dy) >= Math.abs(dx) ? "y" : "x";
        const el = scrollerOf(press.target, axis);
        if (!el) {
          press = null;
          return;
        }
        const at = axis === "y" ? press.y : press.x;
        drag = { el, axis, last: at, trail: [{ t: e.timeStamp, at }] };
        dropClick = true;
      }
      const at = drag.axis === "y" ? e.clientY : e.clientX;
      scrollBy(drag.el, drag.axis, drag.last - at);
      drag.last = at;
      drag.trail.push({ t: e.timeStamp, at });
      while (drag.trail.length > 2 && e.timeStamp - drag.trail[0].t > SAMPLE_MS) drag.trail.shift();
    };

    const onUp = (e: PointerEvent) => {
      if (!press || e.pointerId !== press.id) return;
      const d = drag;
      press = drag = null;
      if (!d) return;
      // The click that follows this release, if any, is part of the drag.
      setTimeout(() => { dropClick = false; });
      const first = d.trail[0], last = d.trail[d.trail.length - 1];
      const span = last.t - first.t;
      // A finger that stopped before it lifted does not glide.
      if (span <= 0 || e.timeStamp - last.t > SAMPLE_MS) return;
      let speed = (first.at - last.at) / span; // px/ms, in the scroll direction
      if (Math.abs(speed) < MIN_SPEED * 4) return;
      let then = performance.now();
      const step = (now: number) => {
        const dt = Math.min(Math.max(now - then, 0), 48);
        then = now;
        scrollBy(d.el, d.axis, speed * dt);
        speed *= FRICTION ** (dt / 16);
        const at = position(d.el, d.axis);
        const edge = (speed < 0 && at <= 0) || (speed > 0 && at >= room(d.el, d.axis) - 1);
        glide = Math.abs(speed) >= MIN_SPEED && !edge ? requestAnimationFrame(step) : 0;
      };
      glide = requestAnimationFrame(step);
    };

    const onCancel = (e: PointerEvent) => {
      if (press && e.pointerId === press.id) press = drag = null;
    };
    const onClick = (e: MouseEvent) => {
      if (!dropClick) return;
      dropClick = false;
      e.preventDefault();
      e.stopPropagation();
    };
    // Links and pictures would start a drag-and-drop of themselves.
    const onDragStart = (e: DragEvent) => e.preventDefault();

    addEventListener("pointerdown", onDown, true);
    addEventListener("pointermove", onMove, true);
    addEventListener("pointerup", onUp, true);
    addEventListener("pointercancel", onCancel, true);
    addEventListener("click", onClick, true);
    addEventListener("dragstart", onDragStart, true);
    addEventListener("wheel", stopGlide, { capture: true, passive: true });
    return () => {
      stopGlide();
      removeEventListener("pointerdown", onDown, true);
      removeEventListener("pointermove", onMove, true);
      removeEventListener("pointerup", onUp, true);
      removeEventListener("pointercancel", onCancel, true);
      removeEventListener("click", onClick, true);
      removeEventListener("dragstart", onDragStart, true);
      removeEventListener("wheel", stopGlide, { capture: true });
    };
  }, []);
}
