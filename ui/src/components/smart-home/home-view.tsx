import { Activity, DoorClosedLocked, DoorOpen, Droplets, Flame, Lock, LockOpen, Shield, ShieldCheck, Siren, Thermometer, ThermometerSun } from "lucide-react";

import { Panel } from "@/components/ui/glassy-dashboard";
import { aiView, api, doorView, greeting, homeSummary, modeView, useNow, type HubEvent, type HubState } from "@/lib/hub";
import { useActions } from "./actions";
import { Big, EventTable, Tile, ViewHead } from "./parts";

export function HomeView({ s, events, online }: { s: HubState; events: HubEvent[]; online: boolean }) {
  const { run, askPIN } = useActions();
  const now = useNow(1000);
  const door = doorView(s, now.getTime());
  const mode = modeView(s);
  const recent = events.filter((e) => e.kind !== "appliance").slice(0, 6);

  const toggleMode = async () => {
    if (mode.away) {
      const pin = await askPIN("PIN to disarm");
      if (pin) run(() => api("/api/security/disarm", { pin }), "Disarmed");
    } else run(() => api("/api/security/arm"), "Away mode — leave the house");
  };

  return (
    <>
      <ViewHead title={greeting(now)} description={homeSummary(s)} />
      <div className="sh-home">
        <Panel title="Front door" subtitle="Physical relay · RFID reader" tone={door.tone}
          className={"sh-door" + (door.pending ? " sh-pending" : "")}
          action={<span className="gd-list-icon sh-panel-icon" aria-hidden="true">{door.open ? <DoorOpen /> : <DoorClosedLocked />}</span>}>
          <Big tone={door.tone}>{door.state}</Big>
          <p className="sh-sub">{door.sub}</p>
          <div className="sh-actions">
            <button type="button" className="gd-primary" disabled={door.lockdown || !online || s.door.relay === 1}
              onClick={() => run(() => api("/api/door/unlock"), "Unlock sent — waiting for the Arduino")}>
              <LockOpen aria-hidden="true" />Unlock
            </button>
            <button type="button" className="gd-secondary" disabled={!online || s.door.relay === 0}
              onClick={() => run(() => api("/api/door/lock"), "Lock sent")}>
              <Lock aria-hidden="true" />Lock
            </button>
          </div>
        </Panel>

        <Panel title="Security mode" subtitle={mode.away ? "Away · intruder detection" : "Home · you are in"} tone={mode.tone}
          className="sh-mode"
          action={<span className="gd-list-icon sh-panel-icon" aria-hidden="true">{mode.away ? <ShieldCheck /> : <Shield />}</span>}>
          <Big tone={mode.tone}>{mode.state}</Big>
          <p className="sh-sub">{mode.sub}</p>
          <div className="sh-actions">
            <button type="button" className={mode.away ? "gd-secondary" : "gd-primary"} onClick={toggleMode}>
              {mode.away ? <><Shield aria-hidden="true" />Disarm (PIN)</> : <><ShieldCheck aria-hidden="true" />Arm (Away)</>}
            </button>
          </div>
        </Panel>

        <Sensors s={s} />

        <Panel title="Recent activity" subtitle="Door, access and security events" className="sh-recent">
          <EventTable events={recent} empty="Nothing has happened yet." />
        </Panel>
      </div>
    </>
  );
}

function Sensors({ s }: { s: HubState }) {
  const x = s.sensors;
  if (!x) {
    const wait = "waiting for telemetry";
    return (
      <>
        <Tile title="Temperature" icon={<Thermometer />} value="—" detail={wait} tone="teal" />
        <Tile title="Humidity" icon={<Droplets />} value="—" detail={wait} />
        <Tile title="Gas" icon={<Flame />} value="—" detail={wait} />
        <Tile title="Motion" icon={<Activity />} value="—" detail={wait} />
      </>
    );
  }
  const hot = x.temp_level === "alarm";
  // MQ module: about 1017 in clean air, it drops below the alarm level with gas.
  const leak = x.gas_level === "emergency";
  const pir = x.pir === 1;
  const cam = s.camera.motion;
  const ai = aiView(s);
  const person = ai.persons.length > 0;
  const moving = pir || cam || person;
  return (
    <>
      <Tile title="Temperature" icon={hot ? <ThermometerSun /> : <Thermometer />}
        value={x.t == null ? "—" : `${x.t.toFixed(1)}°C`}
        detail={"DHT11" + (x.temp_alarm_above ? ` · alarm ≥ ${x.temp_alarm_above}°C` : "")}
        tone={hot ? "coral" : "teal"} pulse={hot} />
      <Tile title="Humidity" icon={<Droplets />} value={x.h == null ? "—" : `${x.h.toFixed(0)}%`} detail="relative" />
      <Tile title="Gas" icon={leak ? <Siren /> : <Flame />} value={leak ? "GAS!" : "OK"}
        detail={`sensor ${x.gas}` + (x.gas_alarm_below ? ` · alarm < ${x.gas_alarm_below}` : "")}
        tone={leak ? "coral" : undefined} pulse={leak} />
      <Tile title="Motion" icon={<Activity />} value={person ? "PERSON" : pir || cam ? "MOTION" : "clear"}
        detail={`PIR ${pir ? "●" : "○"} · cam ${!s.camera.enabled ? "off" : s.camera.ok ? (cam ? "●" : "○") : "n/a"}` +
          (ai.looking ? ` · AI ${person ? "●" : "○"}` : "")}
        tone={moving ? "ochre" : undefined} />
    </>
  );
}
