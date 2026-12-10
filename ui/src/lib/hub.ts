import { useEffect, useRef, useState } from "react";

// What the hub sends: GET /api/state and the "state" events of /api/stream
// (home.go State), plus GET /api/events and the "event" events (events.go).
// Golden rule of the dashboard: a button only sends a request; what is shown
// always comes from the state the Arduino reports back through the hub.

export type Level = "info" | "warn" | "alert";
export type Tone = "teal" | "coral" | "ochre" | "ink";

export interface HubEvent {
  id: number;
  time: string;
  level: Level;
  kind: string;
  msg: string;
  snapshot?: string;
}

export interface Person { x: number; y: number; w: number; h: number; score: number; moving: boolean }

export interface Appliance {
  id: string;
  name: string;
  kind: "light" | "ac" | "heater" | "fan";
  room: string;
  on: boolean;
  level: number;
  target?: number;
  mode?: string;
  active: boolean;
  watts: number;
  inhibit?: string;
}

export interface User { id: string; name: string; tag: string; enabled: boolean; last_seen?: string | null }

export interface HubState {
  link: {
    connected: boolean;
    online: boolean;
    seq: number;
    sig_mode: string;
    stats: { frames: number; bad_sig: number; replays: number; malformed: number; gaps: number; reboots: number };
    last_raw?: string;
    error?: string;
  };
  sensors: {
    t: number | null;
    h: number | null;
    gas: number;
    gas_level: string;
    gas_alarm_below: number;
    pir: number;
    temp_level: string;
    temp_alarm_above: number;
  } | null;
  door: {
    known: boolean;
    relay: number;
    trigger: string;
    lockdown: number;
    want_lockdown: boolean;
    pending: { cmd: string; source: string; user?: string } | null;
    last_scan: { tag: string; name?: string; granted: boolean; at: string } | null;
  };
  security: {
    mode: "HOME" | "AWAY";
    armed: boolean;
    arm_in_s: number;
    intruder: { at: string; reason: string; snapshot?: string } | null;
    gas_emergency: boolean;
    heat_alarm: boolean;
  };
  appliances: Appliance[];
  power_w: number;
  users: User[];
  enroll: { name: string; until: string } | null;
  banner: { level: Level; kind: string; msg: string; at: string; snapshot?: string } | null;
  camera: { enabled: boolean; ok: boolean; error?: string; score: number; motion: boolean; fps: number };
  ai?: {
    enabled: boolean;
    ready: boolean;
    active: boolean;
    ok: boolean;
    model?: string;
    error?: string;
    infer_ms: number;
    persons: Person[] | null;
    age_ms: number;
  };
  sim: boolean;
}

/** POST an action. Every action carries the header the hub requires against CSRF. */
export async function api<T = { ok: boolean }>(path: string, body: object = {}): Promise<T> {
  const r = await fetch(path, {
    method: "POST",
    headers: { "Content-Type": "application/json", "X-Smarthome": "1" },
    body: JSON.stringify(body),
  });
  const j = await r.json().catch(() => ({}));
  if (!r.ok) throw new Error(j.error || r.statusText);
  return j as T;
}

export const snapshotURL = (name: string) => `/api/snapshots/${encodeURIComponent(name)}`;

/**
 * Live state from the hub: the last 300 events first, then the stream. The
 * stream starts with the version of the dashboard files the hub serves; when
 * it reconnects to a hub with other files (an update), the page reloads
 * itself, since the kiosk has no address bar and often no keyboard.
 */
export function useHub(onAlert?: (e: HubEvent) => void) {
  const [state, setState] = useState<HubState | null>(null);
  const [events, setEvents] = useState<HubEvent[]>([]);
  const [connected, setConnected] = useState(true);
  const alert = useRef(onAlert);
  useEffect(() => { alert.current = onAlert; });

  useEffect(() => {
    let source: EventSource | undefined;
    let closed = false;
    let version = "";
    let newest = 0;
    const open = () => {
      source = new EventSource("/api/stream");
      source.addEventListener("hello", (m) => {
        const v = JSON.parse(m.data).web as string;
        if (version && v !== version) location.reload();
        version = v;
      });
      source.addEventListener("state", (m) => {
        setState(JSON.parse(m.data));
        setConnected(true);
      });
      source.addEventListener("event", (m) => {
        const e: HubEvent = JSON.parse(m.data);
        if (e.id <= newest) return;
        newest = e.id;
        setEvents((list) => [e, ...list].slice(0, 500));
        if (e.level === "alert") alert.current?.(e);
      });
      source.onerror = () => {
        setConnected(false);
        // The browser retries by itself, except after an HTTP error: then retry here.
        if (source?.readyState === EventSource.CLOSED) setTimeout(() => { if (!closed) open(); }, 3000);
      };
    };
    fetch("/api/events?limit=300")
      .then((r) => r.json())
      .then((list: HubEvent[]) => {
        if (closed || !Array.isArray(list)) return;
        newest = list[0]?.id ?? 0;
        setEvents(list);
      })
      .catch(() => {})
      .finally(() => { if (!closed) open(); });
    return () => {
      closed = true;
      source?.close();
    };
  }, []);

  return { state, events, connected };
}

/** A clock that re-renders its user every `ms`. */
export function useNow(ms = 1000) {
  const [now, setNow] = useState(() => new Date());
  useEffect(() => {
    const t = setInterval(() => setNow(new Date()), ms);
    return () => clearInterval(t);
  }, [ms]);
  return now;
}

// ------------------------------------------------------------------ views of the state

export const fmtTime = (iso: string) =>
  new Date(iso).toLocaleTimeString([], { hour: "2-digit", minute: "2-digit", second: "2-digit" });
export const fmtClock = (d: Date) => d.toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" });

export const levelTone = (l: Level): Tone => (l === "alert" ? "coral" : l === "warn" ? "ochre" : "ink");

const cap = (s: string) => s.charAt(0).toUpperCase() + s.slice(1);

/** The Arduino's door triggers, in words. */
const TRIGGERS: Record<string, string> = {
  INIT: "start-up",
  AUTO_TIMEOUT: "auto-lock timer",
  DASHBOARD_UI: "dashboard",
  RFID_DETECTED: "RFID tag",
  RFID_GUARDIAN: "RFID access",
  RFID_BLOCKED: "RFID blocked",
  RFID_READ_FAILED: "RFID read failed",
  GAS_EMERGENCY: "gas emergency",
  LOCKDOWN: "lockdown",
  LOCKDOWN_CLEAR: "lockdown cleared",
  LOCKDOWN_REJECT: "unlock refused in lockdown",
  CMD_REJECTED: "command rejected",
};
const triggerText = (t: string) => TRIGGERS[t] ?? t.toLowerCase().replace(/_/g, " ").replace(/\brfid\b/g, "RFID");

/** What the AI person detection says right now: persons only from a fresh result. */
export function aiView(s: HubState) {
  const a = s.ai ?? { enabled: false, ready: false, active: false, ok: false, infer_ms: 0, persons: [], age_ms: -1 };
  const fresh = a.ok && a.age_ms >= 0 && a.age_ms < 2500;
  return { a, looking: a.ready && a.active && a.ok, persons: fresh ? a.persons ?? [] : [] };
}

export function doorView(s: HubState, now = Date.now()) {
  const d = s.door;
  const lockdown = d.lockdown === 1 || d.want_lockdown;
  if (!d.known) {
    return { state: "Unknown", sub: "No telemetry from the Arduino", tone: "ink" as Tone, lockdown, open: false, pending: false };
  }
  const open = d.relay === 1;
  let sub = `Last trigger: ${triggerText(d.trigger)} · relay ${d.relay}`;
  if (d.pending) sub = `${cap(d.pending.cmd.toLowerCase())} sent (${triggerText(d.pending.source)}${d.pending.user ? " · " + d.pending.user : ""}) — waiting for the Arduino…`;
  else if (d.last_scan && now - Date.parse(d.last_scan.at) < 8000) {
    sub = d.last_scan.granted ? `RFID: ${d.last_scan.name} — access granted` : `RFID ${d.last_scan.tag} — access denied`;
  }
  if (lockdown && d.lockdown !== 1) sub += " · lockdown not yet confirmed";
  const tone: Tone = lockdown && !open ? "coral" : open || d.pending ? "ochre" : "teal";
  return { state: (open ? "Unlocked" : "Locked") + (lockdown ? " · lockdown" : ""), sub, tone, lockdown, open, pending: !!d.pending };
}

export function modeView(s: HubState) {
  const sec = s.security;
  const away = sec.mode === "AWAY";
  const watch = s.ai?.ready ? "PIR and camera AI watching" : "PIR and camera watching";
  const tone: Tone = sec.intruder ? "coral" : away ? (sec.armed ? "teal" : "ochre") : "ink";
  return {
    away,
    state: away ? (sec.armed ? "Armed" : "Arming") : "At home",
    sub: away ? (sec.armed ? watch : `Leave now · ${sec.arm_in_s}s`) : "Intruder detection off",
    tone,
  };
}

/**
 * The beat of the link's dot. The sketch sends a frame every 250 ms; the dot
 * blinks once for every four of them, so it beats once a second while signed
 * frames keep coming and stops the moment they do.
 */
export const beat = (frames: number) => Math.floor(frames / 4);

/** The three statuses of the top bar: Arduino link, signatures, mode. */
export function statusChips(s: HubState | null, connected: boolean): { key: string; text: string; tone: Tone; tick?: number }[] {
  if (!s || !connected) return [{ key: "link", text: connected ? "Connecting…" : "Hub offline", tone: connected ? "ink" : "coral" }];
  const l = s.link;
  const link: { text: string; tone: Tone; tick?: number } = l.online
    ? { text: `Arduino online · frame ${l.seq}`, tone: "teal", tick: beat(l.seq) }
    : l.connected ? { text: "Arduino: no valid data", tone: "ochre" } : { text: "Arduino disconnected", tone: "coral" };
  const rejected = l.stats.bad_sig + l.stats.replays;
  const sec = s.security;
  return [
    { key: "link", ...link },
    {
      key: "sig",
      text: l.sig_mode === "none" ? "Frames not signed" : `${l.sig_mode.toUpperCase()} signed · ${rejected} rejected`,
      tone: l.sig_mode === "none" || rejected ? "ochre" : "teal",
    },
    {
      key: "mode",
      text: sec.mode === "AWAY" ? (sec.armed ? "Armed" : `Arming · ${sec.arm_in_s}s`) : "At home",
      tone: sec.mode === "AWAY" ? (sec.armed ? "teal" : "ochre") : "ink",
    },
  ];
}

export function homeSummary(s: HubState) {
  if (s.banner) return s.banner.msg;
  const d = doorView(s);
  const m = modeView(s);
  const parts = [
    !s.door.known ? "Door state unknown" : d.lockdown ? "Lockdown on" : d.open ? "Door unlocked" : "Door locked",
    m.away ? (s.security.armed ? "Armed" : `Arming · ${s.security.arm_in_s}s`) : "At home",
  ];
  if (s.sensors?.t != null) parts.push(`${s.sensors.t.toFixed(1)}°C inside`);
  return parts.join(" · ");
}

export function applianceState(x: Appliance) {
  if (x.inhibit) return "Blocked: " + x.inhibit;
  if (!x.on) return "Off";
  switch (x.kind) {
    case "ac": return x.active ? `${x.mode === "cool" ? "Cooling" : cap(x.mode ?? "on")} · ${Math.round(x.watts)} W` : "At setpoint · idle";
    case "heater": return x.active ? `Heating · ${Math.round(x.watts)} W` : "At setpoint · idle";
    case "light": return `${x.level}% · ${x.watts.toFixed(1)} W`;
    case "fan": return `Speed ${x.level} · ${Math.round(x.watts)} W`;
  }
  return "On";
}
