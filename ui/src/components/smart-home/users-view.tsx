import { KeyRound, Trash, UserPlus, X } from "lucide-react";

import { Panel } from "@/components/ui/glassy-dashboard";
import { api, useNow, type HubState, type User } from "@/lib/hub";
import { useActions } from "./actions";
import { ViewHead } from "./parts";

export function UsersView({ s }: { s: HubState }) {
  const { run, askPIN, askText } = useActions();

  const add = async () => {
    const name = await askText("Name of the new user");
    if (!name) return;
    const pin = await askPIN("Admin PIN");
    if (pin) run(() => api("/api/users/enroll", { name, pin }));
  };

  return (
    <>
      <ViewHead title="Users" description="Residents · each has their own RFID tag."
        actions={<button type="button" className="gd-primary" onClick={add}><UserPlus aria-hidden="true" />Add user</button>} />
      <div className="sh-users">
        {s.enroll && <Enroll name={s.enroll.name} until={s.enroll.until} />}
        <Panel title="Residents" subtitle={`${s.users.length} ${s.users.length === 1 ? "tag" : "tags"} enrolled`}>
          <ul className="sh-user-list">
            {s.users.map((u) => <UserRow key={u.id} u={u} />)}
          </ul>
          {s.users.length === 0 && <p className="gd-empty">No users yet — tap “Add user” and scan a tag.</p>}
        </Panel>
      </div>
    </>
  );
}

function Enroll({ name, until }: { name: string; until: string }) {
  const { run } = useActions();
  const now = useNow(1000);
  const left = Math.max(0, Math.round((Date.parse(until) - now.getTime()) / 1000));
  return (
    <section className="gd-panel sh-enroll" data-gd-enter role="status">
      <span className="gd-list-icon sh-panel-icon" aria-hidden="true"><KeyRound /></span>
      <div>
        <strong>Tap the new tag for {name} on the reader…</strong>
        <small>{left}s left</small>
      </div>
      <button type="button" className="gd-secondary" onClick={() => run(() => api("/api/users/enroll/cancel"))}>
        <X aria-hidden="true" />Cancel
      </button>
    </section>
  );
}

function UserRow({ u }: { u: User }) {
  const { run, askPIN } = useActions();
  const toggle = async () => {
    const pin = await askPIN("Admin PIN");
    if (pin) run(() => api(`/api/users/${u.id}/enable`, { on: !u.enabled, pin }));
  };
  const remove = async () => {
    const pin = await askPIN(`PIN to delete ${u.name}`);
    if (pin) run(() => api(`/api/users/${u.id}/delete`, { pin }), "User removed");
  };
  return (
    <li className="sh-user" data-enabled={u.enabled}>
      <span className="sh-avatar" aria-hidden="true">{u.name.slice(0, 1).toUpperCase()}</span>
      <div className="sh-who">
        <strong>{u.name}{!u.enabled && <span className="sh-off"> · disabled</span>}</strong>
        <small>tag {u.tag} · {u.last_seen ? "last seen " + new Date(u.last_seen).toLocaleString() : "never used"}</small>
      </div>
      <button type="button" className="gd-secondary" onClick={toggle}>{u.enabled ? "Disable" : "Enable"}</button>
      <button type="button" className="gd-secondary sh-danger-outline" onClick={remove}><Trash aria-hidden="true" />Delete</button>
    </li>
  );
}
