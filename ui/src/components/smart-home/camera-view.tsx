import { useEffect, useLayoutEffect, useRef, useState, type CSSProperties } from "react";
import { CameraOff, Image, ScanLine, Activity } from "lucide-react";

import { Panel } from "@/components/ui/glassy-dashboard";
import { aiView, fmtTime, snapshotURL, type HubEvent, type HubState, type Person, type Tone } from "@/lib/hub";
import { useActions } from "./actions";
import { Big, Status, ViewHead } from "./parts";

type Fit = { left: number; top: number; width: number; height: number };

export function CameraView({ s, events }: { s: HubState; events: HubEvent[] }) {
  const { showSnapshot } = useActions();
  const c = s.camera;
  const { a, looking, persons } = aiView(s);
  const snaps = events.filter((e) => e.snapshot).slice(0, 8);

  let state: string, sub: string;
  if (!a.enabled) [state, sub] = ["off", "not configured on this hub"];
  else if (!a.ready) [state, sub] = ["off", a.error || "loading the model…"];
  else if (!a.active) [state, sub] = ["idle", "runs while armed or while this view is open"];
  else if (!looking) [state, sub] = ["…", a.error || "waiting for camera frames"];
  else {
    state = persons.length === 0 ? "nobody" : persons.length === 1 ? "1 person" : `${persons.length} people`;
    sub = `${a.model} · ${a.infer_ms} ms · on the Pi`;
  }
  const aiTone: Tone | undefined = persons.some((p) => p.moving) ? "coral" : persons.length ? "ochre" : undefined;

  const status = !c.enabled ? "camera disabled"
    : c.ok ? `live · ${c.fps.toFixed(1)} fps${c.motion ? " · MOTION" : ""}`
    : "camera: " + (c.error || "offline");
  const statusTone: Tone = !c.enabled ? "ink" : !c.ok ? "ochre" : c.motion ? "coral" : "teal";
  const score = c.score || 0;

  return (
    <>
      <ViewHead title="Camera" description="Live view with the AI person detection running on the Pi."
        actions={<Status tone={statusTone}>{status}</Status>} />
      <div className="sh-camera">
        <LiveView persons={persons} ok={c.enabled && c.ok} status={status} />
        <div className="sh-camera-side">
          <Panel title="AI person detection" subtitle={sub} tone={aiTone}
            action={<span className="gd-list-icon sh-panel-icon" aria-hidden="true"><ScanLine /></span>}>
            <Big tone={aiTone}>{state}</Big>
          </Panel>
          <Panel title="Motion score" subtitle={`${(score * 100).toFixed(1)}% of the image changed`}
            action={<span className="gd-list-icon sh-panel-icon" aria-hidden="true"><Activity /></span>}>
            <div className="gd-capacity-track" role="meter" aria-label="Motion score" aria-valuemin={0} aria-valuemax={100}
              aria-valuenow={Math.round(Math.min(100, score * 400))}>
              <span className="gd-fill sh-motion-fill" data-motion={c.motion}
                style={{ width: `${Math.min(100, score * 400)}%` } as CSSProperties} />
            </div>
          </Panel>
          <Panel title="Snapshots" subtitle="Taken on alarms" className="sh-snaps-panel"
            action={<span className="gd-list-icon sh-panel-icon" aria-hidden="true"><Image /></span>}>
            <div className="sh-snaps">
              {snaps.map((e) => (
                <button type="button" className="sh-thumb" key={e.id} onClick={() => showSnapshot(e.snapshot!, `${fmtTime(e.time)} · ${e.msg}`)}>
                  <img src={snapshotURL(e.snapshot!)} alt={e.msg} loading="lazy" />
                  <span>{fmtTime(e.time)}</span>
                </button>
              ))}
            </div>
            {snaps.length === 0 && <p className="gd-empty">No snapshots yet.</p>}
          </Panel>
        </div>
      </div>
    </>
  );
}

/**
 * The MJPEG stream, only while this view is open and the camera works (it
 * costs the Pi CPU), with the AI boxes on top.
 */
function LiveView({ persons, ok, status }: { persons: Person[]; ok: boolean; status: string }) {
  const [failed, setFailed] = useState(false);
  // A camera that comes back gets a new stream.
  useEffect(() => { if (ok) setFailed(false); }, [ok]);
  const live = ok && !failed;
  return (
    <div className="sh-live" data-ok={live}>
      <div className="sh-live-empty"><CameraOff aria-hidden="true" /><span>{live ? "" : status}</span></div>
      {live && <Stream persons={persons} fail={() => setFailed(true)} />}
    </div>
  );
}

/**
 * The <img> letterboxes the picture inside itself (object-fit: contain), so
 * the overlay is fitted to the picture first.
 */
function Stream({ persons, fail }: { persons: Person[]; fail: () => void }) {
  const img = useRef<HTMLImageElement>(null);
  const [src] = useState(() => `/api/camera.mjpg?t=${Date.now()}`);
  const [fit, setFit] = useState<Fit | null>(null);

  const measure = () => {
    const el = img.current;
    if (!el) return;
    const nw = el.naturalWidth, nh = el.naturalHeight, cw = el.clientWidth, ch = el.clientHeight;
    if (!nw || !nh || !cw || !ch) return setFit((f) => (f ? null : f));
    const k = Math.min(cw / nw, ch / nh);
    const next = { left: el.offsetLeft + (cw - nw * k) / 2, top: el.offsetTop + (ch - nh * k) / 2, width: nw * k, height: nh * k };
    setFit((f) => (f && Math.abs(f.left - next.left) + Math.abs(f.top - next.top) + Math.abs(f.width - next.width) + Math.abs(f.height - next.height) < 1 ? f : next));
  };

  useEffect(() => {
    const el = img.current;
    if (!el) return;
    const observer = new ResizeObserver(() => measure());
    observer.observe(el);
    // Leaving the view must end the stream: removing the source stops the download.
    return () => {
      observer.disconnect();
      el.removeAttribute("src");
    };
  }, []);
  // The picture size is known only once frames arrive: check on every state.
  useLayoutEffect(measure);

  return (
    <>
      <img ref={img} src={src} alt="Live camera" onLoad={measure} onError={fail} />
      {fit && persons.length > 0 && (
        <div className="sh-boxes" style={{ left: fit.left, top: fit.top, width: fit.width, height: fit.height }}>
          {persons.map((p, i) => (
            <div key={i} className="sh-pbox" data-moving={p.moving} data-low={p.y < 0.06}
              style={{ left: `${p.x * 100}%`, top: `${p.y * 100}%`, width: `${p.w * 100}%`, height: `${p.h * 100}%` }}>
              <span>person {Math.round(p.score * 100)}%{p.moving ? " · moving" : ""}</span>
            </div>
          ))}
        </div>
      )}
    </>
  );
}
