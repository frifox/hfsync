import { createContext, useContext, useEffect, useRef, type ReactNode } from "react";
import { Check, CircleAlert, CircleDashed, LoaderCircle, Pause, Search, X } from "lucide-react";
import { Service } from "../bindings/hfsync";
import type { Item, Job, Library, Presence, Version } from "../bindings/hfsync/models";

export type Side = "local" | "backup";
export const placeName: Record<Side, string> = { local: "Local Cache", backup: "Backup" };

export interface Ctx {
  lib: Library | null;
  jobs: Job[];
  run: (p: Promise<unknown>) => Promise<boolean>; // reports errors, returns success
  copy: (items: Item[], toBackup: boolean) => void;
  askDelete: (items: Item[], side: Side, onlyCopy: string[], size: number) => void;
  goFind: (id: string) => void;
}
export const AppCtx = createContext<Ctx>(null!);
export const useApp = () => useContext(AppCtx);

export function size(n: number): string {
  if (n < 1000) return `${n} B`;
  let i = -1;
  do { n /= 1000; i++; } while (n >= 999.5 && i < 3);
  return `${n < 10 ? n.toFixed(1) : Math.round(n)} ${["KB", "MB", "GB", "TB"][i]}`;
}

export function count(n: number): string {
  return Intl.NumberFormat("en", { notation: "compact", maximumFractionDigits: 1 }).format(n);
}

export function errorText(e: unknown): string {
  let m = e instanceof Error ? e.message : String(e);
  try { m = JSON.parse(m).message ?? m; } catch { /* plain text */ }
  return m ? m[0].toUpperCase() + m.slice(1) : "Something went wrong.";
}

export const destination = (j: Job): Side => (j.backup ? "backup" : "local");
/** The active transfer of a version, or of anything in the model without a label. */
export const jobFor = (jobs: Job[], model: string, label: string, to: Side) => {
  const found = jobs.filter((j) => j.model === model && (label === "" || j.label === label || j.label === "") &&
    destination(j) === to && (j.state === "running" || j.state === "queued"));
  return found.find((j) => j.state === "running") ?? found[0];
};

export const percent = (j: Job) => (j.total > 0 ? Math.min(100, Math.max(0, (j.done / j.total) * 100)) : 0);

export function Bar({ value, side, label }: { value: number; side: Side; label: string }) {
  return (
    <div className={`bar ${side}`} role="progressbar" aria-label={label} aria-valuenow={Math.round(value)} aria-valuemin={0} aria-valuemax={100}>
      <i style={{ width: `${value}%` }} />
    </div>
  );
}

/** Progress of a transfer. On hover it turns into Cancel, and Pause for a
 *  download: that can go on later where it stopped, a copy can't. */
export function Transfer({ job, what }: { job: Job; what: string }) {
  const { run } = useApp();
  const download = job.kind === "download";
  const of = job.label || "the whole model";
  if (job.stopping) return <Stopping job={job} />;
  return (
    <span className="swap">
      <Bar value={percent(job)} side={destination(job)} label={what} />
      <small className="num">{job.state === "queued" ? "Waiting" : `${Math.floor(percent(job))}%`}</small>
      <span className="over">
        {download && <button className="small" title={`Pause the download of ${of}, to resume later`} aria-label={`Pause: ${what}`}
          onClick={() => run(Service.Pause(job.id))}><Pause size={12} /><span>Pause</span></button>}
        <button className="small danger" title={`Cancel the ${download ? "download" : "copy"} of ${of} and delete what's unfinished`} aria-label={`Cancel: ${what}`}
          onClick={() => run(Service.CancelJob(job.id))}><X size={13} /><span>Cancel</span></button>
      </span>
    </span>
  );
}

/** Shown from pausing or cancelling a transfer until it has stopped. */
export function Stopping({ job }: { job: Job }) {
  return (
    <span className="stopping" role="status" title="Finishing what is being written to the disk">
      <LoaderCircle size={13} />{job.stopping === "pausing" ? "Pausing…" : "Cancelling…"}
    </span>
  );
}

/** Lights up a model's blocks in the sidebar's disk maps. Done on the elements
 *  directly, as rendering the whole app for every pointer move is wasteful. */
export function point(id: string | null) {
  document.querySelectorAll(".map").forEach((m) => m.classList.toggle("pointing", id !== null));
  document.querySelectorAll<HTMLElement>(".map i").forEach((b) => b.classList.toggle("lit", b.dataset.model === id));
}

export function Mark({ p, side }: { p: Presence; side: Side }) {
  if (p.state === "full") return <Check className={`mark ${side}`} size={15} strokeWidth={2.5} aria-label="Complete" />;
  if (p.state === "partial" || p.state === "unfinished") return <CircleDashed className={`mark ${side}`} size={14} aria-label="Incomplete" />;
  if (p.state === "differs") return <CircleAlert className="mark warn" size={14} aria-label="Different version" />;
  return null;
}

/** What is stored of a model, which turns into a Delete button on hover, with
 *  one to copy it to the other location beside it if that makes sense. */
export function Stored({ p, side, other, item, bytes, canCopy, short, children }: {
  p: Presence; side: Side; other: Presence; item: Item; bytes: number; canCopy?: boolean; short?: boolean; children: ReactNode;
}) {
  const { askDelete, copy } = useApp();
  const to = side === "local" ? "Backup" : "Local";
  const safe = other.state === "full" || other.state === "differs"; // a usable copy remains
  return (
    <span className="swap">
      <Mark p={p} side={side} />{children}
      <span className="over">
        {canCopy && <button className="small good" aria-label={`Copy ${item.id} ${item.label} to ${to}`}
          title={other.state === "differs" ? `Copy to ${to}, replacing the different version there` : other.state === "none" ? `Copy to ${to}` : `Copy to ${to} what's missing there`}
          onClick={() => copy([item], to === "Backup")}>{short ? "To" : "Copy to"} {to}</button>}
        <button className="small danger" title={`Delete from ${placeName[side]}`} aria-label={`Delete ${item.id} ${item.label} from ${placeName[side]}`}
          onClick={() => askDelete([item], side, safe ? [] : [item.id], bytes)}>Delete</button>
      </span>
    </span>
  );
}

export const versionItem = (id: string, v: Version): Item => ({ id, label: v.label, paths: v.files.map((f) => f.path) });

export function SearchField({ value, set, placeholder }: { value: string; set: (v: string) => void; placeholder: string }) {
  const input = useRef<HTMLInputElement>(null);
  return (
    <label className="search wide">
      <Search size={14} />
      <input ref={input} autoFocus placeholder={placeholder} value={value} onChange={(e) => set(e.target.value)} />
      {value && <button type="button" className="icon" aria-label="Clear search" title="Clear" onClick={() => { set(""); input.current?.focus(); }}><X size={14} /></button>}
    </label>
  );
}

export function Modal({ title, corner, children, onClose }: { title: string; corner?: ReactNode; children: ReactNode; onClose: () => void }) {
  const ref = useRef<HTMLDialogElement>(null);
  useEffect(() => { ref.current?.showModal(); }, []);
  return (
    <dialog ref={ref} aria-label={title} onCancel={(e) => { e.preventDefault(); onClose(); }}
      onMouseDown={(e) => { if (e.target === ref.current) onClose(); }}>
      <div className="dialog-body"><div className="dialog-head"><h2>{title}</h2>{corner}</div>{children}</div>
    </dialog>
  );
}
