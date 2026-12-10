import { KeyRound, Lock, LockOpen, ShieldCheck } from "lucide-react";

import { Panel } from "@/components/ui/glassy-dashboard";
import { aiView, api, doorView, homeSummary, modeView, useNow, type HubEvent, type HubState } from "@/lib/hub";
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
      <ViewHead title="Home" description={homeSummary(s)} />
      <div className="sh-home">
        <Panel title="Front door" subtitle="Physical relay · RFID reader" tone={door.tone}
          className={"sh-door" + (door.pending ? " sh-pending" : "")}>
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

        <Panel title="Security mode" subtitle="PIR and camera, while you are away" tone={mode.tone} className="sh-mode">
          <Big tone={mode.tone}>{mode.state}</Big>
          <p className="sh-sub">{mode.sub}</p>
          <div className="sh-actions">
            <button type="button" className={mode.away ? "gd-secondary" : "gd-primary"} onClick={toggleMode}>
              {mode.away ? <><KeyRound aria-hidden="true" />Disarm</> : <><ShieldCheck aria-hidden="true" />Arm away</>}
            </button>
          </div>
        </Panel>

        <Sensors s={s} />

        <Panel title="Recent activity" subtitle="Door, access and security events" className="sh-recent">
          <EventTable events={recent} empty="Nothing has happened yet" />
        </Panel>
      </div>
    </>
  );
}

/** "PIR", "PIR and camera", "PIR, camera and AI". */
const and = (xs: string[]) => (xs.length < 2 ? xs.join("") : `${xs.slice(0, -1).join(", ")} and ${xs[xs.length - 1]}`);

function Sensors({ s }: { s: HubState }) {
  const x = s.sensors;
  if (!x) {
    const wait = "Waiting for telemetry";
    return (
      <>
        <Tile title="Temperature" value="—" detail={wait} />
        <Tile title="Humidity" value="—" detail={wait} />
        <Tile title="Gas" value="—" detail={wait} />
        <Tile title="Motion" value="—" detail={wait} />
      </>
    );
  }
  const hot = x.temp_level === "alarm";
  // MQ module: about 1017 in clean air, it drops below the alarm level with gas.
  const leak = x.gas_level === "emergency";
  const ai = aiView(s);
  const person = ai.persons.length > 0;
  // What saw movement now, or else what is watching for it.
  const seen = [x.pir === 1 && "PIR", s.camera.motion && "camera", person && "AI"].filter((v): v is string => !!v);
  const watching = ["PIR", s.camera.enabled && s.camera.ok && "camera", ai.looking && "AI"].filter((v): v is string => !!v);
  return (
    <>
      <Tile title="Temperature" value={x.t == null ? "—" : `${x.t.toFixed(1)}°C`}
        detail={"DHT11" + (x.temp_alarm_above ? ` · alarm ≥ ${x.temp_alarm_above}°C` : "")}
        tone={hot ? "coral" : undefined} pulse={hot} />
      <Tile title="Humidity" value={x.h == null ? "—" : `${x.h.toFixed(0)}%`} detail="DHT11" />
      <Tile title="Gas" value={leak ? "Leak" : "Normal"}
        detail={`Sensor ${x.gas}` + (x.gas_alarm_below ? ` · alarm < ${x.gas_alarm_below}` : "")}
        tone={leak ? "coral" : undefined} pulse={leak} />
      <Tile title="Motion" value={person ? "Person" : seen.length ? "Motion" : "Clear"}
        detail={seen.length ? `Seen by ${and(seen)}` : `${and(watching)} watching`}
        tone={seen.length ? "ochre" : undefined} />
    </>
  );
}
