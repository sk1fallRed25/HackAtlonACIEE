import { useEffect, useRef, useState, type CSSProperties } from "react";
import { AirVent, Fan, Heater, Lightbulb, Minus, Plus, Power, Zap, type LucideIcon } from "lucide-react";

import { api, applianceState, type Appliance, type HubState } from "@/lib/hub";
import { useActions } from "./actions";
import { ViewHead } from "./parts";

const ICONS: Record<Appliance["kind"], LucideIcon> = { light: Lightbulb, ac: AirVent, heater: Heater, fan: Fan };
const AC_MODES = ["cool", "dry", "fan"];

export function DevicesView({ s }: { s: HubState }) {
  return (
    <>
      <ViewHead title="Devices" description="Mock appliances, simulated against the real room temperature."
        actions={<span className="sh-power" title="Total power"><Zap aria-hidden="true" />{Math.round(s.power_w)} W</span>} />
      <div className="sh-devices">
        {s.appliances.map((x) => <Device key={x.id} x={x} />)}
      </div>
    </>
  );
}

function Device({ x }: { x: Appliance }) {
  const { run } = useActions();
  const set = (patch: object) => run(() => api("/api/appliances/" + x.id, patch));
  const Icon = ICONS[x.kind] ?? Lightbulb;
  const style = { "--glow": (0.15 + x.level / 200).toFixed(2), "--speed": Math.max(1, x.level) } as CSSProperties;

  return (
    <section className="gd-panel sh-device" data-kind={x.kind} data-on={x.on} data-active={x.active}
      data-inhibit={!!x.inhibit || undefined} style={style} data-gd-enter>
      <header className="sh-device-head">
        <span className="sh-device-icon" aria-hidden="true"><Icon /></span>
        <div>
          <h2>{x.name}</h2>
          <p>{x.room}</p>
        </div>
      </header>
      <div className="sh-device-row">
        <p className="sh-device-state">{applianceState(x)}</p>
        <button type="button" className="sh-power-button" aria-pressed={x.on} aria-label={`${x.name}: turn ${x.on ? "off" : "on"}`}
          onClick={() => set({ on: !x.on })}>
          <Power aria-hidden="true" />{x.on ? "ON" : "OFF"}
        </button>
      </div>
      {x.kind === "light" && <Dimmer x={x} commit={(level) => set({ level })} />}
      {x.kind === "fan" && (
        <div className="gd-period sh-speeds" role="group" aria-label="Fan speed">
          {[1, 2, 3].map((n) => (
            <button type="button" key={n} aria-pressed={x.on && x.level === n} onClick={() => set({ on: true, level: n })}>
              Speed {n}
            </button>
          ))}
        </div>
      )}
      {(x.kind === "ac" || x.kind === "heater") && (
        <div className="sh-setpoint">
          <button type="button" className="gd-icon-button" aria-label="Lower the target" onClick={() => set({ target: (x.target ?? 0) - 0.5 })}>
            <Minus aria-hidden="true" />
          </button>
          <span className="sh-target" aria-label="Target temperature">{(x.target ?? 0).toFixed(1)}°</span>
          <button type="button" className="gd-icon-button" aria-label="Raise the target" onClick={() => set({ target: (x.target ?? 0) + 0.5 })}>
            <Plus aria-hidden="true" />
          </button>
        </div>
      )}
      {x.kind === "ac" && (
        <div className="gd-period sh-speeds" role="group" aria-label="Air conditioning mode">
          {AC_MODES.map((m) => (
            <button type="button" key={m} aria-pressed={x.mode === m} onClick={() => set({ mode: m })}>
              {m[0].toUpperCase() + m.slice(1)}
            </button>
          ))}
        </div>
      )}
    </section>
  );
}

/**
 * Brightness in steps of 10, sent when the finger lifts (the native change
 * event), not on every step. While the slider has the focus it shows the
 * finger's value, otherwise the level the hub reports.
 */
function Dimmer({ x, commit }: { x: Appliance; commit: (level: number) => void }) {
  const [draft, setDraft] = useState<number | null>(null);
  const ref = useRef<HTMLInputElement>(null);
  const send = useRef(commit);
  useEffect(() => { send.current = commit; });
  useEffect(() => {
    const input = ref.current;
    if (!input) return;
    const onChange = () => send.current(Number(input.value));
    input.addEventListener("change", onChange);
    return () => input.removeEventListener("change", onChange);
  }, []);
  const value = draft ?? (x.on ? x.level : 0);
  return (
    <label className="sh-dimmer">
      <span className="gd-sr">Brightness of {x.name}</span>
      <input ref={ref} type="range" min={0} max={100} step={10} value={value}
        style={{ "--fill": `${value}%` } as CSSProperties}
        onChange={(e) => setDraft(Number(e.target.value))} onBlur={() => setDraft(null)} />
      <span className="sh-dimmer-value" aria-hidden="true">{value}%</span>
    </label>
  );
}
