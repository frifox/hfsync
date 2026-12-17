import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { Activity, ArrowDownToLine, ArrowRight, Check, ChevronRight, CircleAlert, CircleDashed, Copy, HardDrive, Library as LibraryIcon, Monitor, Moon, PanelLeftClose, PanelLeftOpen, Pause, Play, Search, Settings as Gear, Sun, X } from "lucide-react";
import { Clipboard, Events } from "@wailsio/runtime";
import { Service } from "../bindings/hfsync";
import type { Cached, Item, Job, JobFile, Library, Location, State } from "../bindings/hfsync/models";
import { AppCtx, Bar, destination, errorText, Modal, percent, size, placeName, Stopping, useApp, type Ctx, type Side } from "./ui";
import { LibraryPage } from "./LibraryPage";
import { FindPage } from "./FindPage";

type Page = "library" | "find" | "activity";
interface Deletion { items: Item[]; side: Side; onlyCopy: string[]; size: number }

const disks = (s: State) => [s.local, s.backup].map((l) => `${l.path}|${l.online}`).join();

export function App() {
  const [page, setPage] = useState<Page>("library");
  const [lib, setLib] = useState<Library | null>(null);
  const [jobs, setJobs] = useState<Job[]>([]);
  const [error, setError] = useState("");
  const [model, setModel] = useState<string[]>([]);
  const [deletion, setDeletion] = useState<Deletion | null>(null);
  const [settings, setSettings] = useState(false);
  const [narrow, setNarrow] = useState(() => localStorage.getItem("sidebar") === "narrow");
  const online = useRef("");

  const reload = useCallback(() => Service.Library().then((l) => {
    online.current = disks(l!.state);
    showTheme(l!.state.theme);
    setLib(l);
  }, (e) => setError(errorText(e))), []);

  useEffect(() => {
    reload();
    // A finished transfer keeps showing until the library has what it brought,
    // or its place would look empty for a moment.
    let shown: Job[] = [], latest: Job[] = [], waiting = false;
    const show = () => { shown = latest; setJobs(latest); };
    const update = (jobs: Job[]) => {
      latest = jobs;
      if (waiting) return;
      if (!jobs.some((j) => j.state === "done" && shown.some((o) => o.id === j.id && o.state !== "done"))) { show(); return; }
      waiting = true;
      reload().finally(() => { waiting = false; show(); });
    };
    Service.Jobs().then(update);
    const off = [Events.On("jobs", (e) => update(e.data)), Events.On("changed", () => { reload(); })];
    // Notices disks being connected or removed, and other apps' downloads.
    const poll = setInterval(() => Service.State().then((s) => {
      if (disks(s) !== online.current) { reload(); return; }
      // Free space also changes without us. What the models take up comes from
      // reading the folders, which is left to reload.
      setLib((l) => {
        if (!l || (["local", "backup"] as Side[]).every((k) => Math.abs(l.state[k].free - s[k].free) < 1e7)) return l;
        const now = (k: Side) => ({ ...l.state[k], free: s[k].free, clearable: s[k].clearable, total: s[k].total });
        return { ...l, state: { ...l.state, local: now("local"), backup: now("backup") } } as Library;
      });
    }), 4000);
    window.addEventListener("focus", reload);
    return () => { off.forEach((f) => f()); clearInterval(poll); window.removeEventListener("focus", reload); };
  }, [reload]);

  const run = useCallback(async (p: Promise<unknown>) => {
    try { await p; setError(""); return true; } catch (e) { setError(errorText(e)); return false; }
  }, []);
  const ctx: Ctx = useMemo(() => ({
    lib, jobs, run,
    copy: (items, toBackup) => { run(Service.Copy(items, toBackup)); },
    askDelete: (items, side, onlyCopy, size) => setDeletion({ items, side, onlyCopy, size }),
    goFind: (id) => { setModel([id]); setPage("find"); },
  }), [lib, jobs, run]);
  const active = jobs.filter((j) => j.state === "running" || j.state === "queued").length;
  const failed = jobs.some((j) => j.state === "failed");

  const nav = (p: Page, label: string, Icon: typeof Search, badge?: string) => (
    <button aria-current={page === p ? "page" : undefined} aria-label={label} title={narrow ? label : undefined} onClick={() => setPage(p)}><Icon size={16} /><span>{label}</span>{badge && <em className={failed ? "bad" : ""}>{badge}</em>}</button>
  );
  return (
    <AppCtx.Provider value={ctx}>
      <div className={narrow ? "app narrow" : "app"}>
      <nav className="side">
        <div className="brand">HFSync</div>
        {nav("find", "Find Models", Search)}
        {nav("library", "Library", LibraryIcon)}
        {nav("activity", "Activity", Activity, active ? String(active) : failed ? "!" : undefined)}
        <span className="grow" />
        {!narrow && lib && <Disk l={lib.state.local} side="local" models={lib.models} />}
        {!narrow && lib && (lib.state.backup.path ? <Disk l={lib.state.backup} side="backup" models={lib.models} />
          : <button onClick={() => setSettings(true)}><HardDrive size={16} /><span>Choose backup folder</span></button>)}
        <div className="side-end">
          <button aria-label={narrow ? "Expand sidebar" : "Collapse sidebar"} title={narrow ? "Expand sidebar" : "Collapse sidebar"} aria-expanded={!narrow}
            onClick={() => { setNarrow(!narrow); localStorage.setItem("sidebar", narrow ? "wide" : "narrow"); }}>
            {narrow ? <PanelLeftOpen size={16} /> : <PanelLeftClose size={16} />}
          </button>
          <button aria-label="Settings" title={narrow ? "Settings" : undefined} onClick={() => setSettings(true)}><Gear size={16} /><span>Settings</span></button>
        </div>
      </nav>
      <main>
        {error && <div className="alert" role="alert"><span>{error}</span><button className="icon" aria-label="Dismiss" onClick={() => setError("")}><X size={14} /></button></div>}
        {page === "library" && <LibraryPage />}
        {page === "find" && <FindPage model={model} setModel={setModel} />}
        {page === "activity" && <ActivityPage />}
      </main>
      </div>
      {deletion && <DeleteDialog d={deletion} close={() => setDeletion(null)} />}
      {settings && lib && <SettingsDialog lib={lib} reload={reload} close={() => setSettings(false)} />}
    </AppCtx.Provider>
  );
}

/** A disk: its models as blocks sized by their bytes, and how full it is. */
function Disk({ l, side, models }: { l: Location; side: Side; models: Cached[] }) {
  const here = models.filter((m) => m[side].size > 0).sort((a, b) => b[side].size - a[side].size);
  return (
    <div className={`disk ${side}`} title={l.path}>
      <div className="disk-name"><b>{placeName[side]}</b><small className="num">{l.online ? size(l.used) : "Not connected"}</small></div>
      {l.online && <>
        <div className="map">{here.map((m) => <i key={m.id} data-model={m.id} style={{ flexGrow: m[side].size }} title={`${m.id}, ${size(m[side].size)}`} />)}</div>
        <div className="gauge"><i style={{ width: `${(1 - l.free / l.total) * 100}%` }} /></div>
        <small className="num" title={l.clearable > 1e9 ? `${size(l.free - l.clearable)} is free now. macOS clears up to ${size(l.clearable)} more when it's needed, such as old Time Machine snapshots.` : undefined}>{size(l.free)} free of {size(l.total)}</small>
      </>}
    </div>
  );
}

function ActivityPage() {
  const { jobs } = useApp();
  const { local, backup } = placeName;
  const what = (j: Job) => j.kind === "download" ? ["Hugging Face", placeName[destination(j)]] : j.kind === "backup" ? [local, backup] : [backup, local];
  const status = (j: Job) => {
    if (j.state === "failed") return j.error;
    if (j.state === "done") return `Done, ${size(j.total)} checked`;
    if (j.state === "queued" && j.retryAt) return `Retry ${j.retry} in ${duration(Math.max(0, (j.retryAt - Date.now()) / 1000))}: ${j.error}`;
    if (j.state === "queued") return "Waiting";
    const part = `${size(j.done)} of ${size(j.total)}`;
    if (j.state === "paused") return `Paused at ${part}`;
    if (j.stopping) return part;
    if (j.phase === "waiting") return `${part}, waiting for macOS to free up space`;
    if (j.phase === "repairing") return `${part}, replacing damaged parts of ${j.file}`;
    if (j.phase === "verifying") return `${part}, checking ${j.file}`;
    const left = j.speed > 0 ? (j.total - j.done) / j.speed : 0;
    return `${part}${j.speed ? `, ${size(j.speed)}/s` : ""}${left > 5 ? `, ${duration(left)} left` : ""}`;
  };
  return (
    <section className="page">
      <header><h1>Activity</h1><span className="grow" />{jobs.some((j) => j.state === "done") && <button onClick={() => Service.ClearFinished()}>Clear finished</button>}</header>
      <div className="scroll">
        {jobs.length === 0 && <div className="empty">Downloads and backups will appear here.</div>}
        {[...jobs].reverse().map((j) => <JobRow key={j.id} j={j} route={what(j)} status={status(j)} />)}
      </div>
    </section>
  );
}

function JobRow({ j, route: [from, to], status }: { j: Job; route: string[]; status: string }) {
  const [open, setOpen] = useState(false);
  const name = `${j.model.split("/").pop()}${j.label && ` ${j.label}`}`;
  return (
    <div className={`job ${j.state}`}>
      <div className="head" onClick={() => setOpen(!open)}>
        <button className="icon expand" aria-expanded={open} aria-label={`Files of ${name}`} title="Files"><ChevronRight size={14} className={open ? "turn" : ""} /></button>
        <div className="title"><b>{name}</b><small>{from} <ArrowRight size={11} /> {to}</small></div>
        <div className="tools" onClick={(e) => e.stopPropagation()}>
          {j.stopping ? <Stopping job={j} /> : (j.state === "running" || j.state === "queued") && <button className="icon" aria-label="Pause" title="Pause" onClick={() => Service.Pause(j.id)}><Pause size={15} /></button>}
          {!j.stopping && (j.state === "paused" || j.state === "failed" || j.retryAt > 0) && <button className="icon" aria-label={j.retryAt ? "Retry now" : "Resume"} title={j.retryAt ? "Retry now" : "Resume"} onClick={() => Service.Resume(j.id)}><Play size={15} /></button>}
          {j.stopping !== "cancelling" && <button className="icon" aria-label={j.state === "done" ? "Remove from list" : "Cancel and discard"} title={j.state === "done" ? "Remove from list" : "Cancel and discard"} onClick={() => Service.CancelJob(j.id)}><X size={15} /></button>}
        </div>
        <div className="progress">
          <Bar value={j.state === "done" ? 100 : percent(j)} side={destination(j)} label={j.model} />
          <small className={j.state === "failed" || j.retryAt ? "error" : "num"}>{status}</small>
        </div>
      </div>
      {open && <JobFiles j={j} />}
    </div>
  );
}

function JobFiles({ j }: { j: Job }) {
  const [files, setFiles] = useState<JobFile[]>([]);
  // Every update of the transfers is a new j.
  useEffect(() => {
    let live = true;
    Service.JobFiles(j.id).then((f) => { if (live && f) setFiles(f); }, () => {});
    return () => { live = false; };
  }, [j]);
  const state = (f: JobFile) => {
    if (f.state === "done") return "Done";
    if (f.state === "failed") return "Failed";
    const part = `${Math.floor(f.size ? (f.done / f.size) * 100 : 0)}%`;
    if (f.state === "waiting") return f.done > 0 ? `${j.state === "paused" ? "Paused" : "Waiting"} at ${part}` : "Waiting";
    return j.phase === "verifying" ? "Checking" : j.phase === "repairing" ? `Repairing, ${part}` : part;
  };
  return (
    <ul className="files">
      {files.map((f) => (
        <li key={f.path} className={f.state}>
          {f.state === "done" ? <Check size={13} /> : f.state === "failed" ? <CircleAlert size={13} /> : f.state === "active" ? <ArrowDownToLine size={13} /> : <CircleDashed size={13} />}
          <span>{f.path}</span><small className="num">{size(f.size)}</small><small className="num">{state(f)}</small>
        </li>
      ))}
    </ul>
  );
}

function duration(s: number): string {
  if (s < 90) return `${Math.round(s)} s`;
  if (s < 5400) return `${Math.round(s / 60)} min`;
  return `${(s / 3600).toFixed(1)} h`;
}

function DeleteDialog({ d, close }: { d: Deletion; close: () => void }) {
  const { run } = useApp();
  const [freed, setFreed] = useState<number | null>(null);
  const [problem, setProblem] = useState("");
  const [busy, setBusy] = useState(false);
  const fromBackup = d.side === "backup";
  const where = placeName[d.side], other = placeName[fromBackup ? "local" : "backup"];
  const name = (i: Item) => `${i.id.split("/").pop()}${i.label ? ` ${i.label}` : ""}`;
  useEffect(() => { Service.DeleteSize(d.items, fromBackup).then(setFreed, (e) => setProblem(errorText(e))); }, [d, fromBackup]);
  const what = d.items.length === 1 ? name(d.items[0]) : `${d.items.length} models`;
  return (
    <Modal title={`Delete ${what} from ${where}?`} onClose={close}>
      {d.items.length > 1 && <ul className="list">{d.items.map((i) => <li key={i.id + i.label}>{i.id}</li>)}</ul>}
      {problem ? <p className="error">{problem}</p> : <p>
        {freed === null ? "Working out how much space this frees…" : `This frees ${size(freed)} and can't be undone.`}
        {freed !== null && freed < d.size * 0.98 && " The rest is shared with other models, so it stays."}
      </p>}
      {d.onlyCopy.length > 0 && <p className="banner">
        {d.items.length === 1 ? `There is no complete copy in ${other}.` : `${d.onlyCopy.length} of these have no complete copy in ${other}.`} You would have to download {d.onlyCopy.length === 1 ? "it" : "them"} again.
      </p>}
      <div className="buttons">
        <button autoFocus onClick={close}>Keep</button>
        <button className="danger solid" disabled={busy || freed === null} onClick={async () => { setBusy(true); await run(Service.Delete(d.items, fromBackup)); close(); }}>{busy ? "Deleting…" : "Delete"}</button>
      </div>
    </Modal>
  );
}

/** A model folder: type a path, choose one, or go back to the default. */
function FolderField({ backup, path, auto, reset, act }: {
  backup: boolean; path: string; auto: boolean; reset: string; act: (p: Promise<unknown>) => Promise<void>;
}) {
  const [text, setText] = useState(path);
  useEffect(() => setText(path), [path]);
  const choose = async () => { const p = await Service.ChooseFolder(backup); if (p) await Service.SetFolder(backup, p); };
  const changed = text.trim() !== path && text.trim() !== "";
  return (
    <>
      <form className="buttons left" onSubmit={(e) => { e.preventDefault(); if (changed) act(Service.SetFolder(backup, text)); }}>
        <input aria-label={backup ? "Backup location" : "Local cache"} value={text} spellCheck={false} autoComplete="off" placeholder="Folder path" onChange={(e) => setText(e.target.value)} />
        {changed ? <button className="primary">Save</button> : <button type="button" onClick={() => act(choose())}>Choose…</button>}
      </form>
      {changed && <p className="dim">Models already in the current folder aren't moved.</p>}
      {!auto && !changed && <button className="link" onClick={() => act(Service.SetFolder(backup, ""))}>{reset}</button>}
    </>
  );
}

const themes = [["", "System", Monitor], ["light", "Light", Sun], ["dark", "Dark", Moon]] as const;
const showTheme = (theme: string) => { document.documentElement.dataset.theme = theme; };

function ThemeSwitch({ theme, act }: { theme: string; act: (p: Promise<unknown>) => Promise<void> }) {
  return (
    <div className="toggles themes" role="group" aria-label="Theme">
      {themes.map(([value, label, Icon]) => (
        <button key={label} aria-pressed={theme === value} aria-label={label} title={value ? label : "Same as the system"}
          onClick={() => { showTheme(value); act(Service.SetTheme(value)); }}><Icon size={14} /></button>
      ))}
    </div>
  );
}

/** Saved on Enter, on leaving the field, and on closing Settings. */
function SpeedField({ speed, act, fail }: { speed: number; act: (p: Promise<unknown>) => Promise<void>; fail: (problem: string) => void }) {
  const [text, setText] = useState(speed ? String(speed / 1e6) : "");
  const saved = useRef(speed);
  const save = () => {
    const n = Math.round(Number(text.trim().replace(",", ".")) * 1e6);
    if (!(n >= 0)) return fail("Enter the maximum download speed as a number, such as 10, or leave it empty for no limit.");
    if (n === saved.current) return;
    act(Service.SetMaxSpeed(n).then(() => { saved.current = n; }));
  };
  const latest = useRef(save);
  latest.current = save;
  useEffect(() => () => latest.current(), []);
  return (
    <form className="strip speed" onSubmit={(e) => { e.preventDefault(); save(); }}>
      <label htmlFor="speed" className="dim">Maximum download speed</label>
      <input id="speed" inputMode="decimal" autoComplete="off" placeholder="No limit" value={text} onChange={(e) => setText(e.target.value)} onBlur={save} />
      <span className="dim">MB/s</span>
    </form>
  );
}

function RetryField({ retries, act }: { retries: number; act: (p: Promise<unknown>) => Promise<void> }) {
  const [mode, setMode] = useState(retries < 0 ? "always" : retries ? "some" : "never");
  const [text, setText] = useState(String(retries > 0 ? retries : 3));
  const set = (n: number) => act(Service.SetRetries(n));
  return (
    <div className="strip speed">
      <label htmlFor="retry" className="dim">Retry failed downloads</label>
      {/* Always there, so that nothing moves when it's needed. */}
      <input className="few" style={{ visibility: mode === "some" ? "visible" : "hidden" }} inputMode="numeric" autoComplete="off" aria-label="Number of retries" value={text}
        onChange={(e) => { const t = e.target.value.replace(/\D/g, "").slice(0, 3); setText(t); if (Number(t)) set(Number(t)); }}
        onBlur={() => { if (mode === "some" && !Number(text)) { setText("3"); set(3); } }} />
      <select id="retry" value={mode} onChange={(e) => { const m = e.target.value; setMode(m); set(m === "always" ? -1 : m === "some" ? Number(text) || 3 : 0); }}>
        <option value="never">Don't retry</option>
        <option value="some">Number of times</option>
        <option value="always">Until it works</option>
      </select>
    </div>
  );
}

function SettingsDialog({ lib, reload, close }: { lib: Library; reload: () => void; close: () => void }) {
  const { state } = lib;
  const [token, setToken] = useState("");
  const [problem, setProblem] = useState("");
  const [copied, setCopied] = useState(false);
  const [saving, setSaving] = useState(false);
  const [added, setAdded] = useState("");
  useEffect(() => {
    if (!added) return;
    const t = setTimeout(() => setAdded(""), 5000);
    return () => clearTimeout(t);
  }, [added]);
  const saveToken = async () => {
    setSaving(true); setAdded("");
    await act(Service.SetToken(token).then((user) => {
      setToken("");
      setAdded(user ? `Added token for ${user}` : "Token saved, but it couldn't be checked with Hugging Face");
    }));
    setSaving(false);
  };
  const act = (p: Promise<unknown>) => p.then(() => { setProblem(""); reload(); }, (e) => setProblem(errorText(e)));
  const line = `export HF_HOME=${/[^\w/.-]/.test(state.backup.path) ? `"${state.backup.path}"` : state.backup.path}`;
  return (
    <Modal title="Settings" onClose={close} corner={<ThemeSwitch theme={state.theme} act={act} />}>
      {problem && <p className="error" role="alert">{problem}</p>}
      <section className="card">
        <h3>Local Cache</h3>
        <FolderField backup={false} path={state.local.path} auto={state.localAuto} reset="Use the standard folder" act={act} />
      </section>

      <section className="card">
        <h3>Backup</h3>
        <FolderField backup path={state.backup.path} auto={state.backupAuto} reset="Use the disk HFSync runs from" act={act} />
        {state.backup.path && (
          <div className="strip">
            <p className="dim">To load models straight from the backup, start an app with:</p>
            <p className="snippet"><code>{line}</code>{copied && <small>Copied</small>}<button className="icon" aria-label="Copy" title="Copy" onClick={() => Clipboard.SetText(line).then(() => setCopied(true))}><Copy size={14} /></button></p>
          </div>
        )}
      </section>

      <section className="card">
        <h3>Hugging Face</h3>
        <p className="dim field">Access token</p>
        <form className="buttons left" onSubmit={(e) => { e.preventDefault(); if (!saving) saveToken(); }}>
          <input type="password" autoComplete="off" placeholder="hf_…" aria-label="Access token" value={token} onChange={(e) => setToken(e.target.value)} />
          <span className="tipped" role="status"><button disabled={!token.trim() || saving}>{saving ? "Checking…" : "Save"}</button>{added && <span className="tip">{added}</span>}</span>
          {state.token === "app" && <button type="button" onClick={() => { setAdded(""); act(Service.SetToken("")); }}>Remove</button>}
        </form>
        <SpeedField speed={state.maxSpeed} act={act} fail={setProblem} />
        <RetryField retries={state.retries} act={act} />
      </section>
      <div className="buttons"><button autoFocus onClick={close}>Done</button></div>
    </Modal>
  );
}
