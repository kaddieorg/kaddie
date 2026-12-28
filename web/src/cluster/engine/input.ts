/* Input on the Cluster page. One rule on every view: two fingers moving together on a trackpad, or a mouse wheel,
   move it up, down and sideways; two fingers moving apart or together zoom. A browser reports that pinch as a wheel
   turn with Ctrl held, so Ctrl or ⌘ with a wheel zooms too. Safari reports the pinch as a gesture instead. */
import { wheelZoomFactor } from '../camera';
import { ZOOM_STEP } from '../keys';
import type { TileKey } from '../stacks';
import type { Stage } from './chrome';
import type { ClusterEngine } from './engine';

/** A pointer moved this far is a drag, not a click. */
const DRAG_PX = 5;
/** Let go while moving faster than this (px per ms) and the page glides on. */
const FLING_SPEED = 0.35;
const FLING_MS = { touch: 420, mouse: 180 };
/** Hover is off while the page moves under the pointer. */
const ROLLING_MS = 160;

export interface Input {
  /** Removes the listeners on the stage. */
  stop: () => void;
  /** Listens on the window while the page is on screen; returns how to stop. */
  listen: () => () => void;
}

export function input(engine: ClusterEngine, dom: Stage): Input {
  const { stage, bar, thumb, tip } = dom;
  const down = new Map<number, [number, number]>();
  let moved = 0;
  let velocity = { x: 0, y: 0, t: 0 };
  let rolled = 0;
  const off: (() => void)[] = [];

  const on = <K extends keyof HTMLElementEventMap>(el: HTMLElement, type: K, handler: (e: HTMLElementEventMap[K]) => void, options?: AddEventListenerOptions) => {
    el.addEventListener(type, handler, options);
    off.push(() => el.removeEventListener(type, handler, options));
  };

  const where = (e: { clientX: number; clientY: number }) => {
    const r = stage.getBoundingClientRect();
    return { x: e.clientX - r.left, y: e.clientY - r.top };
  };
  const closest = (e: Event, selector: string) => (e.target instanceof Element ? e.target.closest<HTMLElement>(selector) : null);

  on(stage, 'input', (e) => {
    const box = e.target;
    if (box instanceof HTMLInputElement && box.matches('.pfind')) engine.search(box.dataset.pile as TileKey, box.value);
  });

  on(
    stage,
    'wheel',
    (e) => {
      const zoom = e.ctrlKey || e.metaKey;
      const list = zoom ? null : closest(e, '.plist');
      /* The list inside a stack scrolls on its own. */
      if (list && list.scrollHeight > list.clientHeight + 1) return;
      e.preventDefault();
      if (zoom) {
        const p = where(e);
        engine.zoomBy(wheelZoomFactor(e.deltaY, e.deltaMode), p.x, p.y);
        return;
      }
      const unit = e.deltaMode === 1 ? 30 : 1;
      let dx = e.deltaX * unit;
      let dy = e.deltaY * unit;
      if (e.shiftKey && !dx) [dx, dy] = [dy, 0];
      engine.rolling = true;
      clearTimeout(rolled);
      rolled = window.setTimeout(() => {
        engine.rolling = false;
        engine.go();
      }, ROLLING_MS);
      engine.panBy(-dx, -dy);
    },
    { passive: false },
  );

  /* Safari's pinch. */
  let pinch = 1;
  const gesture = (type: 'gesturestart' | 'gesturechange', handler: (e: Event & { scale: number; clientX: number; clientY: number }) => void) => {
    const listener = (e: Event) => {
      e.preventDefault();
      handler(e as Event & { scale: number; clientX: number; clientY: number });
    };
    stage.addEventListener(type, listener);
    off.push(() => stage.removeEventListener(type, listener));
  };
  gesture('gesturestart', () => (pinch = 1));
  gesture('gesturechange', (e) => {
    if (!(e.scale > 0)) return;
    const p = where(e);
    engine.zoomBy(e.scale / pinch, p.x, p.y);
    pinch = e.scale;
  });

  /* The scrollbar: drag the thumb, or press anywhere on the track to bring the thumb there. */
  const drag = (e: PointerEvent) => engine.drag(e.clientY - bar.getBoundingClientRect().top);
  on(bar, 'pointerdown', (e) => {
    e.stopPropagation();
    e.preventDefault();
    engine.hold(e.target === thumb ? e.clientY - thumb.getBoundingClientRect().top : engine.thumbHeight / 2);
    bar.setPointerCapture?.(e.pointerId);
    bar.classList.add('on');
    tip.hidden = false;
    engine.pointer = null;
    drag(e);
  });
  on(bar, 'pointermove', (e) => {
    e.stopPropagation();
    if (engine.pointer) {
      engine.pointer = null;
      engine.go();
    }
    if (engine.grabbed) drag(e);
  });
  for (const type of ['pointerup', 'pointercancel', 'lostpointercapture'] as const) {
    on(bar, type, () => {
      engine.hold(null);
      bar.classList.remove('on');
      tip.hidden = true;
    });
  }
  on(bar, 'click', (e) => e.stopPropagation());

  on(stage, 'pointerdown', (e) => {
    if (closest(e, '[data-do], .pfind, .plist')) return;
    if (!down.size) {
      moved = 0;
      velocity = { x: 0, y: 0, t: 0 };
    }
    down.set(e.pointerId, [e.clientX, e.clientY]);
  });
  on(stage, 'pointermove', (e) => {
    if (e.pointerType === 'touch') return;
    engine.kb = null;
    engine.pointer = closest(e, '[data-do]') && !closest(e, '[data-card]') ? null : where(e);
    engine.go();
  });
  on(stage, 'pointerleave', () => {
    engine.pointer = null;
    engine.go();
  });
  on(stage, 'click', (e) => {
    const button = closest(e, '[data-do]');
    if (button) engine.act(button.dataset.do!);
    else if (moved <= DRAG_PX && !engine.moving) engine.click(where(e));
  });
  on(stage, 'blur', () => engine.blur());

  function listen() {
    const move = (e: PointerEvent) => {
      const from = down.get(e.pointerId);
      if (!from) return;
      const dx = e.clientX - from[0];
      const dy = e.clientY - from[1];
      if (down.size === 2) {
        const other = [...down].find(([id]) => id !== e.pointerId)![1];
        const before = Math.hypot(from[0] - other[0], from[1] - other[1]);
        const after = Math.hypot(e.clientX - other[0], e.clientY - other[1]);
        moved = 99;
        if (before > 0) {
          const mid = where({ clientX: (e.clientX + other[0]) / 2, clientY: (e.clientY + other[1]) / 2 });
          engine.zoomBy(after / before, mid.x, mid.y);
          engine.snap();
        }
      } else {
        moved += Math.hypot(dx, dy);
        if (moved > DRAG_PX && !engine.moving) {
          engine.dragging = true;
          stage.classList.add('drag');
          engine.panBy(dx, dy);
          engine.snap();
          const t = performance.now();
          const dt = Math.max(8, t - (velocity.t || t));
          const cap = (n: number) => Math.max(-3, Math.min(3, n));
          velocity = { x: cap((0.6 * dx) / dt + 0.4 * velocity.x), y: cap((0.6 * dy) / dt + 0.4 * velocity.y), t };
        }
      }
      down.set(e.pointerId, [e.clientX, e.clientY]);
    };
    /* Let go while still moving and the page glides on a little, further under a finger than under a mouse. With
       reduced motion it stays where it was let go. */
    const up = (e: PointerEvent) => {
      if (!down.delete(e.pointerId) || down.size) return;
      const flung = e.type === 'pointerup' && performance.now() - velocity.t < 80 && Math.hypot(velocity.x, velocity.y) > FLING_SPEED;
      if (engine.dragging && flung && !engine.reduced) {
        const ms = e.pointerType === 'touch' ? FLING_MS.touch : FLING_MS.mouse;
        engine.panBy(velocity.x * ms, velocity.y * ms);
      }
      engine.dragging = false;
      stage.classList.remove('drag');
      engine.go();
    };

    /* Read before anything handles the press: Escape may close the drawer, and then the page must not act too. */
    let drawerOver = false;
    const before = () => {
      drawerOver = !!engine.host?.drawerOver();
    };
    const key = (e: KeyboardEvent) => {
      const t = e.target instanceof Element ? e.target : null;
      if (e.ctrlKey || e.metaKey || e.altKey || t?.closest('input,textarea,select,dialog')) return;
      if (e.key === 'Escape') {
        if (!drawerOver) engine.escape();
      } else if (e.key === '+' || e.key === '=') engine.zoomBy(ZOOM_STEP);
      else if (e.key === '-') engine.zoomBy(1 / ZOOM_STEP);
      else if ((t === stage || t === document.body) && engine.key(e.key)) e.preventDefault();
    };

    window.addEventListener('pointermove', move);
    window.addEventListener('pointerup', up);
    window.addEventListener('pointercancel', up);
    window.addEventListener('keydown', before, true);
    window.addEventListener('keydown', key);
    return () => {
      window.removeEventListener('pointermove', move);
      window.removeEventListener('pointerup', up);
      window.removeEventListener('pointercancel', up);
      window.removeEventListener('keydown', before, true);
      window.removeEventListener('keydown', key);
      down.clear();
      stage.classList.remove('drag');
    };
  }

  return { stop: () => off.forEach((remove) => remove()), listen };
}
