import { useState } from "react";
import { Flame, Footprints, KeyRound, LockKeyhole, Wind } from "lucide-react";

import { Panel } from "@/components/ui/glassy-dashboard";
import { api, beat, fmtTime, snapshotURL, type HubState } from "@/lib/hub";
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
  const rule = s.ai?.ready ? "PIR motion or a person on camera, only while away" : "PIR motion, only while away";
  const l = s.link;
  const st = l.stats;
  const stats: [string, number, boolean?][] = [
    ["Frames", st.frames], ["Bad signature", st.bad_sig, true], ["Replays", st.replays, true],
    ["Malformed", st.malformed], ["Sequence gaps", st.gaps], ["Reboots", st.reboots],
  ];
  const signing = l.sig_mode === "none" ? "frames are not signed" : `every frame is signed (${l.sig_mode.toUpperCase()})`;

  const release = async () => {
    const pin = await askPIN("PIN to release lockdown");
    if (pin) run(() => api("/api/security/lockdown", { on: false, pin }), "Release requested");
  };
  const attack = (kind: "replay" | "spoof") => run(async () => {
    const r = await api<{ verdict: string }>("/api/security/test", { kind });
    setTest(`${kind === "replay" ? "Replay attack" : "Forged frame"} → ${r.verdict}`);
  });

  return (
    <>
      <ViewHead title="Security" description="Lockdown, intruder detection and the signed link to the Arduino" />
      <div className="sh-two">
        <Panel title="Lockdown" subtitle="Blocks RFID and dashboard unlock" tone={engaged || d.want_lockdown ? "coral" : undefined}>
          <Big tone={engaged || d.want_lockdown ? "coral" : undefined}>{engaged ? "Engaged" : d.want_lockdown ? "Requested…" : "Off"}</Big>
          <div className="sh-actions">
            <button type="button" className="gd-primary sh-danger" onClick={() => run(() => api("/api/security/lockdown", { on: true }), "Lockdown requested")}>
              <LockKeyhole aria-hidden="true" />Engage
            </button>
            <button type="button" className="gd-secondary" onClick={release}><KeyRound aria-hidden="true" />Release</button>
          </div>
        </Panel>

        <Panel title="Intruder detection" subtitle={intruder ? `${fmtTime(intruder.at)} · ${intruder.reason}` : rule}
          tone={intruder ? "coral" : undefined}>
          <Big tone={intruder ? "coral" : s.security.armed ? "teal" : undefined}>{intruder ? "Intruder" : s.security.armed ? "Watching" : "Idle"}</Big>
          {intruder?.snapshot && (
            <button type="button" className="sh-thumb" onClick={() => showSnapshot(intruder.snapshot!, `${fmtTime(intruder.at)} · ${intruder.reason}`)}>
              <img src={snapshotURL(intruder.snapshot)} alt="Snapshot of the intruder" />
            </button>
          )}
        </Panel>

        <Panel title="Link integrity" subtitle={`Arduino → Pi · ${signing}`} className="sh-span">
          <div className="sh-stats">
            {stats.map(([name, value, bad]) => (
              <div className="sh-stat" key={name} data-bad={(bad && value > 0) || undefined}>
                <b>{value}</b>
                <span>{name === "Frames" && <i className="sh-tick" key={beat(value)} aria-hidden="true" />}{name}</span>
              </div>
            ))}
          </div>
          <code className="sh-raw">{l.last_raw || l.error || "—"}</code>
          <div className="sh-actions sh-wrap">
            <button type="button" className="gd-secondary" onClick={() => attack("replay")}>Try a replay attack</button>
            <button type="button" className="gd-secondary" onClick={() => attack("spoof")}>Try a forged frame</button>
            {test && <span className="sh-sub sh-test" role="status">{test}</span>}
          </div>
        </Panel>

        {s.sim && (
          <Panel title="Simulator" subtitle="Inject physical events" className="sh-span">
            <div className="sh-actions sh-wrap">
              <span className="sh-sub">Scan a tag</span>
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
