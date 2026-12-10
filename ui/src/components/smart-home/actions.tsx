import { createContext, useContext, useEffect, useMemo, useRef, useState, type ReactNode } from "react";
import { CircleCheck, Delete, TriangleExclamationPoint, X } from "lucide-react";

import { Dialog } from "@/components/ui/glassy-dashboard";
import { snapshotURL } from "@/lib/hub";

// Everything a button may need besides the request itself: a toast with the
// outcome, the touch PIN pad, the touch keyboard and the snapshot viewer.
// The kiosk has no keyboard, so nothing here relies on one (a real keyboard
// still works, which helps on a laptop).

export interface Actions {
  toast(msg: string, error?: boolean): void;
  /** Runs a request; shows okMsg when it worked, the hub's error when not. */
  run(fn: () => Promise<unknown>, okMsg?: string): Promise<void>;
  askPIN(title?: string): Promise<string | null>;
  askText(title: string): Promise<string | null>;
  showSnapshot(name: string, caption?: string): void;
}

const ActionsContext = createContext<Actions | null>(null);

export function useActions() {
  const actions = useContext(ActionsContext);
  if (!actions) throw new Error("useActions outside ActionsProvider");
  return actions;
}

type Prompt =
  | { kind: "pin" | "text"; title: string; resolve: (value: string | null) => void }
  | { kind: "snapshot"; name: string; caption?: string };

type Toast = { id: number; msg: string; error: boolean };

export function ActionsProvider({ children }: { children: ReactNode }) {
  const [toast, setToast] = useState<Toast | null>(null);
  const [prompt, setPrompt] = useState<Prompt | null>(null);
  const current = useRef<Prompt | null>(null);
  const timer = useRef(0);

  const actions = useMemo<Actions>(() => {
    const open = (next: Prompt | null) => {
      // A new prompt replaces the open one: that one answers "cancelled".
      const previous = current.current;
      current.current = next;
      if (previous && previous !== next && previous.kind !== "snapshot") previous.resolve(null);
      setPrompt(next);
    };
    const toast = (msg: string, error = false) => {
      setToast({ id: Date.now(), msg, error });
      clearTimeout(timer.current);
      timer.current = window.setTimeout(() => setToast(null), 3500);
    };
    return {
      toast,
      async run(fn, okMsg) {
        try {
          await fn();
          if (okMsg) toast(okMsg);
        } catch (e) {
          toast(e instanceof Error ? e.message : String(e), true);
        }
      },
      askPIN: (title = "Enter PIN") => new Promise((resolve) => open({ kind: "pin", title, resolve })),
      askText: (title) => new Promise((resolve) => open({ kind: "text", title, resolve })),
      showSnapshot: (name, caption) => open({ kind: "snapshot", name, caption }),
    };
  }, []);

  useEffect(() => () => clearTimeout(timer.current), []);

  const finish = (value: string | null) => {
    const p = current.current;
    current.current = null;
    if (p && p.kind !== "snapshot") p.resolve(value);
    setPrompt(null);
  };

  return (
    <ActionsContext.Provider value={actions}>
      {children}
      {prompt?.kind === "pin" && <PinPad title={prompt.title} done={finish} />}
      {prompt?.kind === "text" && <Keyboard title={prompt.title} done={finish} />}
      {prompt?.kind === "snapshot" && (
        <Dialog title="Snapshot" className="sh-snapshot-dialog" close={() => finish(null)}>
          <img className="sh-snapshot" src={snapshotURL(prompt.name)} alt={prompt.caption ?? "Camera snapshot"} />
          {prompt.caption && <p className="sh-snapshot-caption">{prompt.caption}</p>}
        </Dialog>
      )}
      {toast && (
        <div className="sh-toast" data-error={toast.error} role="status" key={toast.id}>
          {toast.error ? <TriangleExclamationPoint aria-hidden="true" /> : <CircleCheck aria-hidden="true" />}
          <span>{toast.msg}</span>
        </div>
      )}
    </ActionsContext.Provider>
  );
}

/** A real keyboard, when there is one: the focus starts on the dialog's close button. */
function useKeys(handle: (key: string) => boolean) {
  const latest = useRef(handle);
  useEffect(() => { latest.current = handle; });
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (!e.ctrlKey && !e.altKey && !e.metaKey && latest.current(e.key)) e.preventDefault();
    };
    addEventListener("keydown", onKey);
    return () => removeEventListener("keydown", onKey);
  }, []);
}

// ------------------------------------------------------------------ PIN pad

const PIN_KEYS = ["1", "2", "3", "4", "5", "6", "7", "8", "9", "✕", "0", "⌫"];

/** Digits only, sent 0.7 s after the last key once there are at least 4. */
function PinPad({ title, done }: { title: string; done: (pin: string | null) => void }) {
  const [pin, setPin] = useState("");
  const timer = useRef(0);
  useEffect(() => () => clearTimeout(timer.current), []);

  const press = (k: string) => {
    clearTimeout(timer.current);
    if (k === "✕") return done(null);
    const next = k === "⌫" ? pin.slice(0, -1) : pin.length < 8 ? pin + k : pin;
    setPin(next);
    if (next.length >= 4) timer.current = window.setTimeout(() => done(next), 700);
  };
  useKeys((key) => {
    if (/^[0-9]$/.test(key)) press(key);
    else if (key === "Backspace") press("⌫");
    else if (key === "Enter" && pin.length >= 4) {
      clearTimeout(timer.current);
      done(pin);
    } else return false;
    return true;
  });

  return (
    <Dialog title={title} className="sh-pin-dialog" close={() => done(null)}>
      <div className="sh-pin">
        <div className="sh-pin-dots" aria-label={`${pin.length} digits entered`} role="status">
          {Array.from({ length: Math.max(4, pin.length) }, (_, i) => (
            <i key={i} data-filled={i < pin.length} />
          ))}
        </div>
        <div className="sh-keypad">
          {PIN_KEYS.map((k) => (
            <button
              type="button"
              key={k}
              data-key={k}
              aria-label={k === "✕" ? "Cancel" : k === "⌫" ? "Delete digit" : k}
              onClick={() => press(k)}
            >
              {k === "⌫" ? <Delete aria-hidden="true" /> : k === "✕" ? <X aria-hidden="true" /> : k}
            </button>
          ))}
        </div>
      </div>
    </Dialog>
  );
}

// ------------------------------------------------------------------ keyboard

const LETTERS = "QWERTYUIOPASDFGHJKL-ZXCVBNM.".split("");
const MAX_TEXT = 32;

/** Capital letter at the start of each word, the rest lower case. */
function Keyboard({ title, done }: { title: string; done: (text: string | null) => void }) {
  const [text, setText] = useState("");
  const type = (k: string) =>
    setText((t) => (t.length >= MAX_TEXT ? t : t + (t.length && !t.endsWith(" ") ? k.toLowerCase() : k)));
  const space = () => setText((t) => (t.length >= MAX_TEXT || !t || t.endsWith(" ") ? t : t + " "));
  const back = () => setText((t) => t.slice(0, -1));
  const ok = () => done(text.trim() || null);
  useKeys((key) => {
    if (/^[a-zA-Z.-]$/.test(key)) type(key.toUpperCase());
    else if (key === " ") space();
    else if (key === "Backspace") back();
    else if (key === "Enter") ok();
    else return false;
    return true;
  });

  return (
    <Dialog title={title} className="sh-kbd-dialog" close={() => done(null)}>
      <div className="sh-kbd">
        <output className="sh-kbd-input" aria-live="polite">{text || " "}</output>
        <div className="sh-keyboard">
          {LETTERS.map((k) => (
            <button type="button" key={k} onClick={() => type(k)}>{k}</button>
          ))}
          <button type="button" className="sh-w2" aria-label="Delete letter" onClick={back}><Delete aria-hidden="true" /></button>
          <button type="button" className="sh-w2" onClick={() => done(null)}>Cancel</button>
          <button type="button" className="sh-w5" onClick={space}>Space</button>
          <button type="button" className="sh-w3 sh-ok" disabled={!text.trim()} onClick={ok}>OK</button>
        </div>
      </div>
    </Dialog>
  );
}
