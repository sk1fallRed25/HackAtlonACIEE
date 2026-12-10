import { useState } from "react";
import { Footprints, Flame, KeyRound, LockKeyhole, Radio, ScanLine, ShieldExclamationPoint, Wind } from "lucide-react";

import { Panel } from "@/components/ui/glassy-dashboard";
import { api, fmtTime, snapshotURL, type HubState } from "@/lib/hub";
import { useActions } from "./actions";
import { Big, ViewHead } from "./parts";

// Fixed demo tags (enrol them through Users → Add user), plus a random unknown one.
const DEMO_TAGS: [string, () => string][] = [
  ["Demo tag A", () => "A1B2C3D4"],
  ["Demo tag B", () => "B5B6B7B8"],
  ["Unknown tag", () => "DEAD" + Math.floor(Math.random() * 9000 + 1000)],
];

export function SecurityView({ s }: { s: HubState }) {
  const { run, askPIN, showSnapshot } = useActions();
  const [test, setTest] = useState("");
  const d = s.door;
  const engaged = d.lockdown === 1;
  const intruder = s.security.intruder;
  const rule = s.ai?.ready ? "PIR motion or a person on camera (AI), only while AWAY" : "PIR motion, only while AWAY";
  const st = s.link.stats;
  const stats: [string, number, boolean?][] = [
    ["frames", st.frames], ["bad signature", st.bad_sig, true], ["replays", st.replays, true],
    ["malformed", st.malformed], ["seq gaps", st.gaps], ["reboots", st.reboots],
  ];

  const release = async () => {
    const pin = await askPIN("PIN to release lockdown");
    if (pin) run(() => api("/api/security/lockdown", { on: false, pin }), "Release requested");
  };
  const attack = (kind: "replay" | "spoof") => run(async () => {
    const r = await api<{ verdict: string }>("/api/security/test", { kind });
    setTest(`${kind} → ${r.verdict}`);
  });

  return (
    <>
      <ViewHead title="Security" description="Lockdown, intruder detection and the signed link to the Arduino." />
      <div className="sh-two">
        <Panel title="Lockdown" subtitle="Blocks RFID and dashboard unlock" tone={engaged || d.want_lockdown ? "coral" : undefined}
          action={<span className="gd-list-icon sh-panel-icon" aria-hidden="true"><LockKeyhole /></span>}>
          <Big tone={engaged || d.want_lockdown ? "coral" : undefined}>{engaged ? "ENGAGED" : d.want_lockdown ? "REQUESTED…" : "off"}</Big>
          <div className="sh-actions">
            <button type="button" className="gd-primary sh-danger" onClick={() => run(() => api("/api/security/lockdown", { on: true }), "Lockdown requested")}>
              Engage
            </button>
            <button type="button" className="gd-secondary" onClick={release}><KeyRound aria-hidden="true" />Release (PIN)</button>
          </div>
        </Panel>

        <Panel title="Intruder detection" subtitle={intruder ? `${fmtTime(intruder.at)} · ${intruder.reason}` : rule}
          tone={intruder ? "coral" : undefined}
          action={<span className="gd-list-icon sh-panel-icon" aria-hidden="true"><ShieldExclamationPoint /></span>}>
          <Big tone={intruder ? "coral" : s.security.armed ? "teal" : undefined}>{intruder ? "INTRUDER" : s.security.armed ? "watching" : "idle"}</Big>
          {intruder?.snapshot && (
            <button type="button" className="sh-thumb" onClick={() => showSnapshot(intruder.snapshot!, `${fmtTime(intruder.at)} · ${intruder.reason}`)}>
              <img src={snapshotURL(intruder.snapshot)} alt="Snapshot of the intruder" />
            </button>
          )}
        </Panel>

        <Panel title="Link integrity" subtitle="Arduino → Pi · every frame is signed" className="sh-span"
          action={<span className="gd-list-icon sh-panel-icon" aria-hidden="true"><Radio /></span>}>
          <div className="sh-stats">
            {stats.map(([name, value, bad]) => (
              <div className="sh-stat" key={name} data-bad={(bad && value > 0) || undefined}>
                <b>{value}</b><span>{name}</span>
              </div>
            ))}
          </div>
          <code className="sh-raw">{s.link.last_raw || s.link.error || "—"}</code>
          <div className="sh-actions sh-wrap">
            <button type="button" className="gd-secondary" onClick={() => attack("replay")}>Test: replay attack</button>
            <button type="button" className="gd-secondary" onClick={() => attack("spoof")}>Test: forged frame</button>
            {test && <span className="sh-sub sh-test" role="status">{test}</span>}
          </div>
        </Panel>

        {s.sim && (
          <Panel title="Simulator" subtitle="Inject physical events" className="sh-span"
            action={<span className="gd-list-icon sh-panel-icon" aria-hidden="true"><ScanLine /></span>}>
            <div className="sh-actions sh-wrap">
              <span className="sh-sub">Scan tag:</span>
              {DEMO_TAGS.map(([label, tag]) => (
                <button type="button" className="gd-secondary" key={label}
                  onClick={() => run(() => api("/api/sim/rfid", { tag: tag() }), label + " scanned")}>
                  {label}
                </button>
              ))}
            </div>
            <div className="sh-actions sh-wrap">
              <button type="button" className="gd-secondary" onClick={() => run(() => api("/api/sim/motion"), "PIR motion injected")}>
                <Footprints aria-hidden="true" />PIR motion
              </button>
              <button type="button" className="gd-primary sh-danger" onClick={() => run(() => api("/api/sim/gas", { on: true }))}>
                <Flame aria-hidden="true" />Gas leak
              </button>
              <button type="button" className="gd-secondary" onClick={() => run(() => api("/api/sim/gas", { on: false }))}>
                <Wind aria-hidden="true" />Clear gas
              </button>
            </div>
          </Panel>
        )}
      </div>
    </>
  );
}
