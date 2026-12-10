import { useState } from "react";

import { Panel } from "@/components/ui/glassy-dashboard";
import type { HubEvent } from "@/lib/hub";
import { EventTable, ViewHead } from "./parts";

const FILTERS = [
  { id: "", label: "All" },
  { id: "door", label: "Door" },
  { id: "access", label: "Access" },
  { id: "security", label: "Security" },
  { id: "alert", label: "Alerts" },
];

export function LogView({ events }: { events: HubEvent[] }) {
  const [filter, setFilter] = useState("");
  const shown = events
    .filter((e) => !filter || (filter === "alert" ? e.level === "alert" : e.kind === filter))
    .slice(0, 150);
  return (
    <>
      <ViewHead title="Activity log" description="Everything the hub saw, newest first."
        actions={
          <div className="gd-period" role="group" aria-label="Filter the log">
            {FILTERS.map((f) => (
              <button type="button" key={f.id} aria-pressed={filter === f.id} onClick={() => setFilter(f.id)}>{f.label}</button>
            ))}
          </div>
        } />
      <Panel title={filter === "alert" ? "Alerts" : FILTERS.find((f) => f.id === filter)!.label + " events"}
        subtitle={`${shown.length} shown`} className="sh-log">
        <EventTable events={shown} empty="No events match this filter." />
      </Panel>
    </>
  );
}
