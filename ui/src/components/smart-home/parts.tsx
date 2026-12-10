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

/** A sensor value. A tone fills the tile: teal for the main one, coral for an alarm, ochre for activity. */
export function Tile({ title, icon, value, detail, tone, pulse }: {
  title: string;
  icon: ReactNode;
  value: ReactNode;
  detail: ReactNode;
  tone?: Tone;
  pulse?: boolean;
}) {
  return (
    <article className="gd-metric sh-tile" data-tone={tone} data-pulse={pulse || undefined} data-gd-enter>
      <div className="gd-metric-head"><span>{title}</span><span className="gd-metric-icon" aria-hidden="true">{icon}</span></div>
      <strong className="gd-metric-value">{value}</strong>
      <div className="gd-metric-caption"><span>{detail}</span></div>
    </article>
  );
}

/** The big state line of a panel (LOCKED, ARMED…), in the panel's tone. */
export function Big({ children, tone }: { children: ReactNode; tone?: Tone }) {
  return <div className="sh-big" data-tone={tone}>{children}</div>;
}

export function Status({ tone, children }: { tone: Tone; children: ReactNode }) {
  return <span className="gd-status" data-state={tone}><i aria-hidden="true" />{children}</span>;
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
