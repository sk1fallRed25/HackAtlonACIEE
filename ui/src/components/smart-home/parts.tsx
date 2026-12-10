import type { ReactNode } from "react";
import { Camera } from "lucide-react";

import { fmtTime, levelTone, type HubEvent, type Tone } from "@/lib/hub";
import { useActions } from "./actions";

// Small pieces shared by the views, drawn with the Glassy Dashboard classes.

export function ViewHead({ title, description, actions }: { title: string; description: ReactNode; actions?: ReactNode }) {
  return (
    <header className="gd-view-head">
      <div>
        <h1>{title}</h1>
        <p>{description}</p>
      </div>
      {actions && <div className="gd-view-actions">{actions}</div>}
    </header>
  );
}

/**
 * A sensor value: a label, the figure and where it comes from. The tile stays
 * neutral while all is well; activity (ochre) colours the figure, an alarm
 * (coral) fills the tile.
 */
export function Tile({ title, value, detail, tone, pulse }: {
  title: string;
  value: ReactNode;
  detail: ReactNode;
  tone?: Tone;
  pulse?: boolean;
}) {
  return (
    <article className="gd-metric sh-tile" data-tone={tone} data-pulse={pulse || undefined} data-gd-enter>
      <span className="gd-metric-head">{title}</span>
      <strong className="gd-metric-value">{value}</strong>
      <span className="gd-metric-caption">{detail}</span>
    </article>
  );
}

/** The big state line of a panel (Locked, Armed…), in the panel's tone. */
export function Big({ children, tone }: { children: ReactNode; tone?: Tone }) {
  return <div className="sh-big" data-tone={tone}>{children}</div>;
}

/** A coloured dot and quiet words. With a tick, the dot blinks each time the tick changes. */
export function Status({ tone, tick, children }: { tone: Tone; tick?: number; children: ReactNode }) {
  return (
    <span className="gd-status" data-state={tone}>
      <i aria-hidden="true" key={tick} data-tick={tick === undefined ? undefined : ""} />
      {children}
    </span>
  );
}

export function EventTable({ events, empty }: { events: HubEvent[]; empty: string }) {
  const { showSnapshot } = useActions();
  return (
    <div className="gd-table-scroll sh-events">
      <table>
        <thead>
          <tr><th scope="col">Time</th><th scope="col">Kind</th><th scope="col">Event</th></tr>
        </thead>
        <tbody>
          {events.map((e) => (
            <tr key={e.id} data-level={e.level}>
              <td>{fmtTime(e.time)}</td>
              <td><Status tone={levelTone(e.level)}>{e.kind}</Status></td>
              <td className="sh-msg">
                {e.msg}
                {e.snapshot && (
                  <button type="button" className="sh-snap-button" aria-label="Show the camera snapshot"
                    onClick={() => showSnapshot(e.snapshot!, `${fmtTime(e.time)} · ${e.msg}`)}>
                    <Camera aria-hidden="true" />
                  </button>
                )}
              </td>
            </tr>
          ))}
        </tbody>
      </table>
      {events.length === 0 && <p className="gd-empty">{empty}</p>}
    </div>
  );
}
