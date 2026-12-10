import { useEffect, useRef, useState } from "react";
import { useGSAP } from "@gsap/react";
import { gsap } from "gsap";
import {
  ArrowUpRight, Bell, Cctv, Flame, House, Lightbulb, Moon, Power, ScrollText, Shield, Siren, Sun, ThermometerSun, Users,
} from "lucide-react";

import { Dialog, GlassDock, studioPhoto, useNavigationReducedMotion, type DockItem } from "@/components/ui/glassy-dashboard";
import { ActionsProvider, useActions } from "@/components/smart-home/actions";
import { CameraView } from "@/components/smart-home/camera-view";
import { DevicesView } from "@/components/smart-home/devices-view";
import { HomeView } from "@/components/smart-home/home-view";
import { LogView } from "@/components/smart-home/log-view";
import { Status, ViewHead } from "@/components/smart-home/parts";
import { SecurityView } from "@/components/smart-home/security-view";
import { UsersView } from "@/components/smart-home/users-view";
import "@/components/smart-home/smart-home.css";
import { useDragScroll } from "@/lib/drag-scroll";
import { api, fmtClock, fmtTime, snapshotURL, statusChips, useHub, useNow, type HubEvent, type HubState } from "@/lib/hub";

gsap.registerPlugin(useGSAP);

const VIEWS = [
  { id: "home", label: "Home", short: "Home", icon: House },
  { id: "security", label: "Security", short: "Security", icon: Shield },
  { id: "devices", label: "Devices", short: "Devices", icon: Lightbulb },
  { id: "camera", label: "Camera", short: "Camera", icon: Cctv },
  { id: "users", label: "Users", short: "Users", icon: Users },
  { id: "log", label: "Activity log", short: "Log", icon: ScrollText },
] as const;

type ViewId = (typeof VIEWS)[number]["id"];

// The address can open a view directly, e.g. http://127.0.0.1:8080/#camera
// (#appliances is the old name of #devices).
function routeFromHash(): ViewId {
  const id = location.hash.slice(1);
  return VIEWS.find((v) => v.id === id)?.id ?? (id === "appliances" ? "devices" : "home");
}

type Theme = "light" | "dark";

/** The hub's own 800x480 screen: the kiosk rules of smart-home.css. */
const KIOSK = "(min-width: 761px) and (max-height: 620px)";

function useMedia(query: string) {
  const [match, setMatch] = useState(() => matchMedia(query).matches);
  useEffect(() => {
    const media = matchMedia(query);
    const update = () => setMatch(media.matches);
    media.addEventListener("change", update);
    update();
    return () => media.removeEventListener("change", update);
  }, [query]);
  return match;
}

function initialTheme(): Theme {
  try {
    const saved = localStorage.getItem("sh-theme");
    if (saved === "light" || saved === "dark") return saved;
  } catch { /* no storage: follow the system */ }
  return matchMedia("(prefers-color-scheme: dark)").matches ? "dark" : "light";
}

/**
 * The page is the Glassy Dashboard frame: the photo behind frosted glass, a
 * top bar, a dock and the stage that shows one view at a time. Its colours
 * are custom properties of .gd-app, so everything that draws (dialogs and
 * toasts included) lives inside it.
 */
export default function App() {
  const [theme, setTheme] = useState<Theme>(initialTheme);
  // The kiosk's touchscreen arrives as a mouse: a finger drag must scroll.
  useDragScroll();
  useEffect(() => {
    // shadcn/ui components read the theme from the root element.
    document.documentElement.classList.toggle("dark", theme === "dark");
  }, [theme]);
  const toggleTheme = () => {
    const next = theme === "light" ? "dark" : "light";
    setTheme(next);
    try { localStorage.setItem("sh-theme", next); } catch { /* not kept */ }
  };
  return (
    <div className="gd-app sh-app" data-theme={theme}>
      <img className="gd-background" src={studioPhoto} alt="" aria-hidden="true" fetchPriority="high" />
      <ActionsProvider>
        <SmartHome theme={theme} toggleTheme={toggleTheme} />
      </ActionsProvider>
    </div>
  );
}

function SmartHome({ theme, toggleTheme }: { theme: Theme; toggleTheme: () => void }) {
  const { toast, run, askPIN } = useActions();
  // Closes the dashboard on the Pi's screen; the PIN keeps passers-by off the desktop.
  const closeApp = async () => {
    const pin = await askPIN("PIN to close the app");
    if (pin) run(() => api("/api/kiosk/close", { pin }), "Closing the app");
  };
  const [unread, setUnread] = useState(0);
  const { state, events, connected } = useHub((e) => {
    toast(e.msg, true);
    setUnread((n) => n + 1);
  });
  const [view, setView] = useState<ViewId>(routeFromHash);
  const [alerts, setAlerts] = useState(false);
  const scroll = useRef<HTMLDivElement>(null);
  const content = useRef<HTMLDivElement>(null);
  // On the Pi's own screen a view opens at once: animating it costs more than it gives.
  const kiosk = useMedia(KIOSK);
  const reduced = useNavigationReducedMotion(!kiosk);
  const ready = !!state;

  const select = (next: ViewId) => {
    if (location.hash !== `#${next}`) history.pushState(null, "", `#${next}`);
    setView(next);
  };
  useEffect(() => {
    const restore = () => setView(routeFromHash());
    addEventListener("popstate", restore);
    addEventListener("hashchange", restore);
    return () => {
      removeEventListener("popstate", restore);
      removeEventListener("hashchange", restore);
    };
  }, []);
  useEffect(() => {
    // A block, not an expression: scrollTo() returns a promise in new Chromium
    // and React would take it for the effect's clean-up function.
    scroll.current?.scrollTo({ top: 0 });
  }, [view]);

  // Panels rise into place when a view opens (and when the first state arrives).
  useGSAP(() => {
    const items = content.current?.querySelectorAll("[data-gd-enter]");
    if (reduced || !items?.length) return;
    // power4.out is the dashboard's one curve, cubic-bezier(.22, 1, .36, 1); the stagger stays under a quarter second.
    gsap.from(items, {
      y: 8, opacity: 0, stagger: Math.min(0.04, 0.24 / items.length), duration: 0.4, ease: "power4.out", clearProps: "transform,opacity",
    });
  }, { scope: content, dependencies: [view, ready, reduced], revertOnUpdate: true });

  const online = connected && !!state?.link.online;
  const alarm = !!state && (!!state.security.intruder || state.security.gas_emergency || state.security.heat_alarm);
  const dock: DockItem<ViewId>[] = VIEWS.map((v) => ({ ...v, alert: v.id === "security" && alarm }));

  return (
    <>
      <div className="gd-surround">
        <header className="gd-top sh-top">
          <div className="gd-brand">
            <span className="gd-logo" aria-hidden="true"><House /></span>
            <div><strong>Smart Home</strong><small>{state?.sim ? "Simulator" : "Raspberry Pi hub"}</small></div>
          </div>
          <div className="sh-chips" role="status" aria-label="Hub status">
            {statusChips(state, connected).map((c) => <Status key={c.key} tone={c.tone} tick={c.tick}>{c.text}</Status>)}
          </div>
          <div className="gd-top-actions">
            <Clock />
            <button type="button" className="gd-icon-button" title={theme === "light" ? "Dark theme" : "Light theme"}
              aria-label={theme === "light" ? "Switch to the dark theme" : "Switch to the light theme"} onClick={toggleTheme}>
              {theme === "light" ? <Moon aria-hidden="true" /> : <Sun aria-hidden="true" />}
            </button>
            <button type="button" className="gd-icon-button gd-notices" aria-label={unread ? `Alerts, ${unread} new` : "Alerts"}
              onClick={() => { setUnread(0); setAlerts(true); }}>
              <Bell aria-hidden="true" />{unread > 0 && <i aria-hidden="true" />}
            </button>
            <button type="button" className="gd-icon-button" title="Close the app" aria-label="Close the app" onClick={closeApp}>
              <Power aria-hidden="true" />
            </button>
          </div>
        </header>

        <div className="gd-stage-wrap">
          <GlassDock items={dock} active={view} side select={select} label="Rooms and tools" />
          <main className="gd-stage">
            <div className="gd-stage-scroll" ref={scroll}>
              <div className="gd-content" ref={content} key={view} data-view={view}>
                {state ? <View view={view} s={state} events={events} online={online} /> : (
                  <ViewHead title="Smart Home" description={connected ? "Connecting to the hub…" : "The hub is offline — retrying…"} />
                )}
              </div>
            </div>
          </main>
          <GlassDock items={dock} active={view} select={select} label="Views" />
        </div>
        <footer className="gd-footer">
          <span>Smart Home Hub · everything stays on the Pi</span>
          <a href="https://unsplash.com/photos/e0oJLc5FYsg" target="_blank" rel="noreferrer">
            Photo by GoodLifeConstruction<ArrowUpRight aria-hidden="true" />
          </a>
        </footer>
      </div>

      {alerts && <AlertsDialog events={events} close={() => setAlerts(false)} openLog={() => { setAlerts(false); select("log"); }} />}
      <AlarmBanner banner={state?.banner ?? null} />
    </>
  );
}

function View({ view, s, events, online }: { view: ViewId; s: HubState; events: HubEvent[]; online: boolean }) {
  switch (view) {
    case "home": return <HomeView s={s} events={events} online={online} />;
    case "security": return <SecurityView s={s} />;
    case "devices": return <DevicesView s={s} />;
    case "camera": return <CameraView s={s} events={events} />;
    case "users": return <UsersView s={s} />;
    case "log": return <LogView events={events} />;
  }
}

function Clock() {
  const now = useNow(1000);
  return <time className="sh-clock" dateTime={now.toISOString()}>{fmtClock(now)}</time>;
}

function AlertsDialog({ events, close, openLog }: { events: HubEvent[]; close: () => void; openLog: () => void }) {
  const { showSnapshot } = useActions();
  const list = events.filter((e) => e.level === "alert").slice(0, 20);
  return (
    <Dialog title="Alerts" close={close} className="sh-alerts-dialog">
      <div className="gd-quick-list">
        {list.map((e) => (
          <button type="button" key={e.id} onClick={() => (e.snapshot ? showSnapshot(e.snapshot, `${fmtTime(e.time)} · ${e.msg}`) : openLog())}>
            <Siren aria-hidden="true" />
            <div><strong>{e.msg}</strong><small>{fmtTime(e.time)} · {e.kind}{e.snapshot ? " · snapshot" : ""}</small></div>
          </button>
        ))}
        {list.length === 0 && <p className="gd-empty">No alerts</p>}
      </div>
      <button type="button" className="gd-secondary sh-dialog-action" onClick={openLog}>
        <ScrollText aria-hidden="true" />Open the activity log
      </button>
    </Dialog>
  );
}

const ALARM_TITLES: Record<string, string> = { gas: "Gas emergency", heat: "High temperature" };

/**
 * Full-screen alarm. A modal <dialog> opened last sits above everything,
 * other dialogs included; only Acknowledge (or the hub clearing the alarm)
 * closes it.
 */
function AlarmBanner({ banner }: { banner: HubState["banner"] }) {
  const { run } = useActions();
  const ref = useRef<HTMLDialogElement>(null);
  const latest = useRef(banner);
  useEffect(() => {
    latest.current = banner;
    const d = ref.current;
    if (!d) return;
    if (banner && !d.open) d.showModal();
    else if (!banner && d.open) d.close();
  }, [banner]);
  const reopen = () => requestAnimationFrame(() => {
    if (latest.current && ref.current && !ref.current.open) ref.current.showModal();
  });
  const Icon = banner?.kind === "gas" ? Flame : banner?.kind === "heat" ? ThermometerSun : Siren;

  return (
    <dialog ref={ref} className="gd-dialog sh-alarm" data-kind={banner?.kind} aria-labelledby="sh-alarm-title"
      onCancel={(e) => e.preventDefault()} onClose={reopen}>
      {banner && (
        <section className="gd-dialog-inner">
          <span className="sh-alarm-icon" aria-hidden="true"><Icon /></span>
          <h2 id="sh-alarm-title">{ALARM_TITLES[banner.kind] ?? "Security alert"}</h2>
          <p className="sh-alarm-msg">{banner.msg}</p>
          {banner.snapshot && <img className="sh-alarm-snap" src={snapshotURL(banner.snapshot)} alt="Camera snapshot" />}
          <button type="button" className="gd-primary sh-ack" onClick={() => run(() => api("/api/security/ack"))}>Acknowledge</button>
        </section>
      )}
    </dialog>
  );
}
