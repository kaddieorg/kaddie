/* The lines under the column titles: what could not be read, or may not be listed (states.ts). One line each,
   starting under its column's title and running over the empty head of its neighbours. */
import type { ColumnHead } from '../camera';
import { BAND, NOTE_H, type GridLayout, type Viewport } from '../grid';
import type { Note } from '../states';
import { h, move, setHidden } from './dom';

export class HeadNotes {
  private readonly box = h('div', { class: 'hnotes', role: 'status' });
  private notes: readonly Note[] = [];
  private lines: { el: HTMLElement; width: number }[] = [];
  private said = '';
  private wide = true;

  constructor(private readonly stage: HTMLElement) {
    stage.appendChild(this.box);
  }

  /** The words. Nothing moves here. */
  paint(layout: GridLayout, notes: readonly Note[]): void {
    this.wide = layout.wide;
    this.notes = notes;
    const said = JSON.stringify([notes, layout.wide]);
    if (said === this.said || (!this.said && !notes.length)) return;
    this.said = said;
    /* The room the lines take under the column titles (app.css `.noted`). */
    this.stage.classList.toggle('noted', notes.length > 0);
    this.stage.style.setProperty('--noted', `${notes.length * NOTE_H * (layout.wide ? 1 : 2)}px`);
    this.lines = notes.map((note) => {
      const retry = note.retry === 'all' ? 'all' : note.retry?.join(' ');
      const el = h('p', {}, note.text, retry ? ' ' : null, retry ? h('button', { type: 'button', 'data-do': `retry:${retry}` }, 'Retry') : null);
      return { el, width: 0 };
    });
    this.box.replaceChildren(...this.lines.map((l) => l.el));
    /* A narrow screen has no columns to line up with: the lines start at the left. */
    if (!layout.wide) this.place([], { width: 0, height: 0 });
  }

  place(columns: readonly ColumnHead[], viewport: Viewport): void {
    this.lines.forEach((line, i) => {
      /* On a narrow screen a line may wrap, so it is given room for two. */
      const y = BAND[this.wide ? 0 : 1] - 6 + i * NOTE_H * (this.wide ? 1 : 2);
      if (!this.wide) return move(line.el, 12, y);
      const head = columns.find((c) => c.column.id === this.notes[i]!.column);
      setHidden(line.el, !head || head.hidden);
      if (!head || head.hidden) return;
      line.width ||= line.el.offsetWidth;
      move(line.el, Math.max(8, Math.min(head.x, viewport.width - line.width - 8)), y);
    });
  }
}
