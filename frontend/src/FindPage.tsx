import { Fragment, useEffect, useMemo, useRef, useState, type CSSProperties, type PointerEvent as ReactPointerEvent, type ReactNode } from "react";
import { ArrowDownToLine, ArrowLeft, Check, ChevronDown, ChevronRight, ChevronUp, ExternalLink, Heart, ListTree, Lock, Play, X, type LucideIcon } from "lucide-react";
import { abilities, Capabilities, choices, stripWidth, tasksFor } from "./Capabilities";
import { Service } from "../bindings/hfsync";
import type { Detail, Format, Job, Result, Version } from "../bindings/hfsync/models";
import { count, destination, errorText, jobFor, placeName, SearchField, size, Stored, Transfer, useApp, versionItem, type Side } from "./ui";

const sorts = [["trendingScore", "Trending"], ["downloads", "Most downloaded"], ["likes", "Most liked"], ["lastModified", "Recently updated"]];

/** Button that opens a list. Like a native menu, it also works by pressing the
 *  button, dragging to an item and releasing: items get that release from drop(). */
function Dropdown({ label, name, children }: {
  label: string; name: string; children: (drop: (act: () => void) => () => void, close: () => void) => ReactNode;
}) {
  const [open, setOpen] = useState(false);
  const box = useRef<HTMLDivElement>(null);
  const pressed = useRef(false); // the mouse button went down on our button
  useEffect(() => {
    if (!open) return;
    const down = (e: MouseEvent) => { if (!box.current?.contains(e.target as Node)) setOpen(false); };
    const up = () => { pressed.current = false; };
    const key = (e: KeyboardEvent) => {
      if (e.key === "Escape") { e.stopImmediatePropagation(); setOpen(false); box.current?.querySelector("button")?.focus(); }
      if (e.key !== "ArrowDown" && e.key !== "ArrowUp") return;
      e.preventDefault();
      const items = [...box.current!.querySelectorAll<HTMLElement>(".choices :is(input, button)")];
      const i = items.indexOf(document.activeElement as HTMLElement), n = items.length;
      items[e.key === "ArrowDown" ? (i + 1) % n : (Math.max(i, 0) - 1 + n) % n]?.focus();
    };
    window.addEventListener("mousedown", down);
    window.addEventListener("mouseup", up);
    window.addEventListener("keydown", key, true);
    return () => { window.removeEventListener("mousedown", down); window.removeEventListener("mouseup", up); window.removeEventListener("keydown", key, true); };
  }, [open]);
  return (
    <div className="picker" ref={box}>
      <button aria-haspopup="true" aria-expanded={open} aria-label={`${name}: ${label}`}
        onMouseDown={(e) => { if (e.button === 0) { pressed.current = true; setOpen(!open); } }}
        onClick={(e) => { if (e.detail === 0) setOpen(!open); /* keyboard */ }}>
        {label}<ChevronDown size={13} />
      </button>
      {open && <div className="menu" role="group" aria-label={name}>{children((act) => () => { if (pressed.current) act(); }, () => setOpen(false))}</div>}
    </div>
  );
}

/** Menu for ticking any number of things. All and none both mean "any". */
function MultiPicker({ name, any, several, items, picked, setPicked }: {
  name: string; any: string; several: string; items: { id: string; name: string; icon?: LucideIcon }[]; picked: string[]; setPicked: (p: string[]) => void;
}) {
  const flip = (id: string) => setPicked(picked.includes(id) ? picked.filter((t) => t !== id) : [...picked, id]);
  const names = items.filter((f) => picked.includes(f.id)).map((f) => f.name);
  const label = names.length === 0 || names.length === items.length ? any : names.length === 1 ? names[0] : `${names.length} ${several}`;
  return (
    <Dropdown name={name} label={label}>{(drop) => <>
      <div className="choices">
        {items.map((f) => (
          <label key={f.id} onMouseUp={drop(() => flip(f.id))}>
            <input type="checkbox" checked={picked.includes(f.id)} onChange={() => flip(f.id)} />{f.icon && <f.icon size={14} />}{f.name}
          </label>
        ))}
      </div>
      <div className="menu-end">
        <button className="small" onClick={() => setPicked(items.map((f) => f.id))}>Select all</button>
        <button className="small" onClick={() => setPicked([])}>Select none</button>
      </div>
    </>}</Dropdown>
  );
}

function SortPicker({ sort, setSort }: { sort: string; setSort: (s: string) => void }) {
  return (
    <Dropdown name="Sort by" label={sorts.find(([v]) => v === sort)![1]}>{(drop, close) => (
      <div className="choices">
        {sorts.map(([v, l]) => {
          const choose = () => { setSort(v); close(); };
          return (
            <button key={v} role="radio" aria-checked={v === sort} onMouseUp={drop(choose)} onClick={choose}>
              <Check size={13} strokeWidth={2.5} style={{ visibility: v === sort ? "visible" : "hidden" }} />{l}
            </button>
          );
        })}
      </div>
    )}</Dropdown>
  );
}

type Status = "none" | "partial" | "full" | "interrupted";
const statusText: Record<Status, string> = {
  none: "Not downloaded", partial: "Partly downloaded", full: "Downloaded", interrupted: "Download interrupted: resume or delete it",
};

/** What is stored of each model, in either location. */
function useStatus(): (id: string) => Status {
  const { lib, jobs } = useApp();
  return useMemo(() => {
    const models = new Map(lib?.models?.map((m) => [m.id, m]));
    return (id) => {
      const mine = jobs.filter((j) => j.model === id && j.kind !== "backup");
      const m = models.get(id);
      if (mine.some((j) => j.state === "running" || j.state === "queued") || m?.busy) return "partial";
      if (m?.interrupted || mine.some((j) => j.kind === "download" && (j.state === "paused" || j.state === "failed"))) return "interrupted";
      const here = m?.versions ?? [];
      const main = here.filter((v) => v.kind === "model");
      const states = (main.length ? main : here).map((v) => [v.local.state, v.backup.state])
        .map((s) => (s.includes("full") || s.includes("differs") ? "full" : s.every((x) => x === "none") ? "none" : "partial"))
        .filter((x) => x !== "none");
      return states.length === 0 ? "none" : states.includes("partial") ? "partial" : "full";
    };
  }, [lib, jobs]);
}

const split = (id: string) => (id.includes("/") ? id.split("/") : ["", id]);
type Column = "status" | "owner" | "name" | "abilities" | "format" | "downloads" | "likes";
const order: Status[] = ["none", "full", "partial", "interrupted"];

/** A result in the tree. Parents that aren't among the results have no data. */
interface Branch { id: string; r?: Result; children: Branch[]; up?: Branch }

/** Puts results under the model they were made from, keeping their order. */
function grow(results: Result[]): Branch[] {
  const all = new Map<string, Branch>();
  for (const r of results) all.set(r.id, { id: r.id, r, children: [] });
  for (const r of results) {
    if (!r.parent) continue;
    const node = all.get(r.id)!;
    const up = all.get(r.parent) ?? { id: r.parent, children: [] };
    let top: Branch | undefined = up;
    while (top && top !== node) top = top.up;
    if (top) continue; // two models naming each other
    all.set(r.parent, up);
    node.up = up;
    up.children.push(node);
  }
  const roots = new Set<Branch>();
  for (const r of results) {
    let top = all.get(r.id)!;
    while (top.up) top = top.up;
    roots.add(top); // a family takes the place of its best member
  }
  return [...roots];
}

function Hit({ id, r, on, open, status, tree }: {
  id: string; r?: Result; on: boolean; open: () => void; status: Status;
  /** rails: for each level above, whether its line goes on below this row. */
  tree?: { rails: boolean[]; count: number; closed: boolean; flip: () => void };
}) {
  const [owner, name] = split(id);
  return (
    <div className={tree ? "hit treed" : "hit"} style={tree && { "--deep": tree.rails.length } as CSSProperties} aria-current={on} title={id} onClick={(e) => { if (!(e.target as Element).closest("button")) open(); }}
      onMouseDown={(e) => { if (e.button === 1 && tree?.count) { e.preventDefault(); tree.flip(); } /* scroll wheel */ }}>
      {tree && (
        <span className="gutter">
          {tree.rails.map((more, i) => i < tree.rails.length - 1
            ? <i key={i} className={more ? "rail" : ""} />
            : <i key={i} className={more ? "rail tee" : "elbow tee"} />)}
          <span className={tree.count === 0 ? (tree.rails.length ? "leaf" : "") : tree.closed ? "" : "open"}>{tree.count > 0 && <button className="icon" onClick={tree.flip} aria-expanded={!tree.closed} aria-label={`${tree.count} under ${name}`} title={tree.closed ? "Show models made from this" : "Hide models made from this"}>
            <ChevronRight size={13} className={tree.closed ? "" : "turn"} />
          </button>}</span>
        </span>
      )}
      <i className={`dot ${status}`} role="img" aria-label={statusText[status]} title={statusText[status]} />
      <span className="dim owner">{owner}</span>
      <span className="who">
        <button className="label" onClick={open}>{name}</button>
        {r?.gated && <Lock size={11} aria-label="Needs approval" />}
        {tree && tree.closed && <span className="tag">{tree.count} hidden</span>}
      </span>
      <Capabilities task={r?.task ?? ""} />
      <span className="dim formats">{r?.formats.join(", ")}</span>
      <span className="dim num">{r && <><ArrowDownToLine size={11} aria-label="Downloads" />{count(r.downloads)}</>}</span>
      <span className="dim num likes">{r && <><Heart size={11} aria-label="Likes" />{count(r.likes)}</>}</span>
    </div>
  );
}

export function FindPage({ model, setModel }: { model: string[]; setModel: (m: string[]) => void }) {
  const [query, setQuery] = useState("");
  const [known, setKnown] = useState<Format[]>([]);
  useEffect(() => { Service.Formats().then(setKnown); }, []);
  const [formats, setFormats] = useState<string[]>([]);
  const [can, setCan] = useState<string[]>([]);
  const [sort, setSort] = useState("trendingScore");
  const [hits, setHits] = useState<Result[] | null>(null);
  const [error, setError] = useState("");
  const [by, setBy] = useState<{ column: Column; down: boolean } | null>(null);
  const current = model[model.length - 1];
  const status = useStatus();
  const [tree, setTree] = useState(() => localStorage.getItem("tree") !== "off");
  const [closed, setClosed] = useState<Set<string>>(new Set()); // collapsed parents

  const shown = useMemo(() => {
    if (!by || !hits) return hits;
    const key = (r: Result): string | number => {
      switch (by.column) {
        case "status": return order.indexOf(status(r.id));
        case "owner": return split(r.id)[0].toLowerCase();
        case "name": return split(r.id)[1].toLowerCase();
        case "abilities": return Object.values(abilities(r.task)).flat().join(" ");
        case "format": return r.formats.join(", ").toLowerCase();
        default: return r[by.column];
      }
    };
    return [...hits].sort((a, b) => {
      const x = key(a), y = key(b);
      const c = typeof x === "number" ? x - (y as number) : x.localeCompare(y as string, undefined, { numeric: true });
      return by.down ? -c : c;
    });
  }, [hits, by, status]);
  const families = useMemo(() => (tree && shown ? grow(shown) : []), [tree, shown]);
  const total = (b: Branch): number => b.children.reduce((n, c) => n + 1 + total(c), 0);
  const branch = (b: Branch, rails: boolean[]): ReactNode => (
    <Fragment key={b.id}>
      <Hit id={b.id} r={b.r} status={status(b.id)} on={b.id === current} open={() => setModel([b.id])}
        tree={{ rails, count: total(b), closed: closed.has(b.id), flip: () => {
          const next = new Set(closed);
          if (!next.delete(b.id)) next.add(b.id);
          setClosed(next);
        } }} />
      {!closed.has(b.id) && b.children.map((c, i) => branch(c, [...rails, i < b.children.length - 1]))}
    </Fragment>
  );
  const fit = Math.max(46, ...(hits ?? []).map((r) => stripWidth(r.task))); // 46: the column's title
  const header = (column: Column, label: string, cls = "") => {
    const on = by?.column === column;
    const first = column === "status" || column === "downloads" || column === "likes"; // start with the highest
    return (
      <button className={cls} aria-label={`Sort by ${column === "status" ? "download status" : column === "abilities" ? "capabilities" : label.toLowerCase()}`} aria-pressed={on} title={column === "status" ? "Sort by download status" : undefined}
        onClick={() => setBy({ column, down: on ? !by.down : first })}>
        {label}{on && (by.down ? <ChevronDown size={12} /> : <ChevronUp size={12} />)}
      </button>
    );
  };

  useEffect(() => {
    let live = true;
    const t = setTimeout(() => {
      setError("");
      Service.Search(query, formats, tasksFor(can), sort).then((r) => live && setHits(r), (e) => live && (setHits([]), setError(errorText(e))));
    }, query || formats.length || can.length ? 350 : 0); // wait for typing, or more ticks
    return () => { live = false; clearTimeout(t); };
  }, [query, formats, can, sort]);

  return (
    <section className="page">
      <header>
        <h1>Find Models</h1>
        <SearchField value={query} set={setQuery} placeholder="Search Hugging Face, or paste a model link" />
        <button className="toggle" aria-pressed={tree} aria-label="Group by parent model" title="Group models under the model they were made from"
          onClick={() => { setTree(!tree); localStorage.setItem("tree", tree ? "off" : "on"); }}><ListTree size={15} /></button>
        <MultiPicker name="Capabilities" any="Any capabilities" several="capabilities" items={choices} picked={can} setPicked={setCan} />
        <MultiPicker name="Formats" any="Any format" several="formats" items={known.map((f) => ({ id: f.tag, name: f.name }))} picked={formats} setPicked={setFormats} />
        <SortPicker sort={sort} setSort={(v) => { setSort(v); setBy(null); }} />
      </header>
      <div className="split">
        <div className="hits" style={{ "--can": `${fit}px` } as CSSProperties}>
          {error && <p className="error">{error}</p>}
          {!hits && <div className="empty">Searching…</div>}
          {hits && hits.length > 0 && <div className={tree ? "hit head treed" : "hit head"}>
            {tree && <span className="gutter"><span /></span>}{header("status", "", "state")}{header("owner", "Publisher")}{header("name", "Model")}{header("abilities", "Can do")}{header("format", "Format", "formats")}{header("downloads", "Downloads", "num")}{header("likes", "Likes", "num likes")}
          </div>}
          {tree ? families.map((b) => branch(b, [])) : shown?.map((r) => <Hit key={r.id} id={r.id} r={r} status={status(r.id)} on={r.id === current} open={() => setModel([r.id])} />)}
          {hits?.length === 0 && !error && <div className="empty">No models found.</div>}
        </div>
        <DetailPanel model={model} setModel={setModel} />
      </div>
    </section>
  );
}

const panelWidth = { normal: 480, min: 400, key: "panelWidth" };

/** Overlay for the last model in the list; the others are where Back leads.
 *  Its left edge can be dragged, and the width is remembered. */
export function DetailPanel({ model, setModel }: { model: string[]; setModel: (m: string[]) => void }) {
  const current = model[model.length - 1];
  const [width, setWidth] = useState(() => Math.max(panelWidth.min, Number(localStorage.getItem(panelWidth.key)) || panelWidth.normal));
  const box = useRef<HTMLElement>(null);
  const resize = (w: number) => {
    const room = box.current!.parentElement!.clientWidth; // the panel may cover all but a strip of the list
    const next = Math.round(Math.max(panelWidth.min, Math.min(w, room - 60)));
    setWidth(next);
    localStorage.setItem(panelWidth.key, String(next));
  };
  const grab = (e: ReactPointerEvent<HTMLDivElement>) => {
    if (e.button !== 0) return;
    e.preventDefault();
    const bar = e.currentTarget, from = e.clientX, start = box.current!.offsetWidth;
    bar.setPointerCapture(e.pointerId);
    const move = (m: PointerEvent) => resize(start + from - m.clientX);
    bar.addEventListener("pointermove", move);
    bar.addEventListener("lostpointercapture", () => bar.removeEventListener("pointermove", move), { once: true });
  };
  useEffect(() => {
    if (!current) return;
    const close = (e: KeyboardEvent) => { if (e.key === "Escape" && !document.querySelector("dialog[open]")) setModel([]); };
    window.addEventListener("keydown", close);
    return () => window.removeEventListener("keydown", close);
  }, [current, setModel]);
  if (!current) return null;
  return (
    <aside className="panel" ref={box} style={{ width }} aria-label={`Versions of ${current}`}>
      <div className="grip" role="separator" aria-orientation="vertical" aria-label="Panel width" aria-valuenow={width} tabIndex={0} title="Drag to resize, double-click to reset"
        onPointerDown={grab} onDoubleClick={() => resize(panelWidth.normal)}
        onKeyDown={(e) => { if (e.key === "ArrowLeft") resize(width + 30); if (e.key === "ArrowRight") resize(width - 30); }} />
      <ModelDetail key={current} id={current} back={model.length > 1 ? () => setModel(model.slice(0, -1)) : undefined}
        open={(id) => setModel([...model, id])} close={() => setModel([])} />
    </aside>
  );
}

function ModelDetail({ id, back, open, close }: { id: string; back?: () => void; open: (id: string) => void; close: () => void }) {
  const { lib, run } = useApp();
  const status = useStatus();
  const [busy, setBusy] = useState(false);
  const act = async (p: Promise<unknown>) => { setBusy(true); await run(p); setBusy(false); };
  const [d, setD] = useState<Detail | null>(null);
  const [related, setRelated] = useState<Result[]>([]);
  const [error, setError] = useState("");
  const [vision, setVision] = useState("");
  const first = useRef(true);

  useEffect(() => {
    let live = true;
    Service.Model(id).then((m) => {
      if (!live) return;
      setD(m);
      setError("");
      if (first.current) {
        first.current = false;
        const addons = m!.versions.filter((v) => v.kind === "vision");
        setVision((addons.find((v) => /^F16/.test(v.label)) ?? addons[0])?.key ?? "");
      }
    }, (e) => live && setError(errorText(e)));
    return () => { live = false; };
  }, [id, lib?.models]); // these change whenever files on disk do
  useEffect(() => { Service.Related(id).then(setRelated, () => setRelated([])); }, [id]);

  const addons = d?.versions.filter((v) => v.kind === "vision") ?? [];
  const main = d?.versions.filter((v) => v.kind === "model") ?? [];
  const extra = d?.versions.filter((v) => v.kind === "extra") ?? [];
  const addon = addons.find((v) => v.key === vision);
  return (
    <div className="detail">
      <div className="detail-head">
        {back && <button className="icon" onClick={back} aria-label="Back" title="Back"><ArrowLeft size={15} /></button>}
        <div><h2>{split(id)[1]}</h2><p>{split(id)[0]}</p></div>
        <button className="icon" onClick={close} aria-label="Close" title="Close"><X size={15} /></button>
      </div>
      <p className="facts">
        {d && <>{d.task && <span>{d.task[0].toUpperCase() + d.task.slice(1)}</span>}
          <span><ArrowDownToLine size={12} />{count(d.downloads)} downloads</span><span><Heart size={12} />{count(d.likes)} likes</span></>}
        <button className="link" onClick={() => Service.OpenPage(id)}>Model page <ExternalLink size={12} /></button>
      </p>
      {d?.gated && <p className="banner"><Lock size={14} /> This model needs approval. Accept its terms on the model page, then add your access token in Settings.</p>}
      {status(id) === "interrupted" && (
        <div className="banner stopped">
          <span>A download of this model was interrupted.</span>
          <button className="small" disabled={busy} onClick={() => act(Service.ResumeInterrupted(id))}>Resume</button>
          <button className="small danger" disabled={busy} onClick={() => act(Service.DeleteInterrupted(id))}>Delete unfinished</button>
        </div>
      )}
      {error && <p className="error">{error}</p>}
      {!d && !error && <div className="empty">Loading versions…</div>}
      {addons.length > 0 && (
        <label className="addon">Vision add-on
          <select value={vision} onChange={(e) => setVision(e.target.value)}>
            <option value="">Don't include</option>
            {addons.map((v) => <option key={v.key} value={v.key}>{v.label}, {size(v.size)}</option>)}
          </select>
          <small>Lets GGUF versions read images. Downloaded along with them.</small>
        </label>
      )}
      {d && main.length > 0 && (
        <div className="offer-head"><span>Version</span><span className="slots"><span>{placeName.local}</span>{lib?.state.backup.path && <span>{placeName.backup}</span>}</span></div>
      )}
      {d && main.map((v) => <VersionRow key={v.key} d={d} v={v} addon={v.format === "GGUF" ? addon : undefined} />)}
      {d && extra.length > 0 && <details><summary>Other files in this repo</summary>{extra.map((v) => <VersionRow key={v.key} d={d} v={v} />)}</details>}
      {related.length > 0 && (
        <details>
          <summary>Quantized versions by others ({related.length})</summary>
          <div className="related">{related.map((r) => <Hit key={r.id} id={r.id} r={r} status={status(r.id)} on={false} open={() => open(r.id)} />)}</div>
        </details>
      )}
    </div>
  );
}

function VersionRow({ d, v, addon }: { d: Detail; v: Version; addon?: Version }) {
  const { lib } = useApp();
  const [open, setOpen] = useState(false);
  const wanted = addon ? [v, addon] : [v];
  return (
    <div className="offer">
      <button className="name" onClick={() => setOpen(!open)} aria-expanded={open}>
        <ChevronRight size={14} className={open ? "turn" : ""} />
        <span className="title"><b>{v.label}</b><small><span className="weight num">{size(v.size)}</span>{v.format}</small></span>
      </button>
      <span className="slots">
        <Slot d={d} wanted={wanted} side="local" />
        {lib?.state.backup.path && <Slot d={d} wanted={wanted} side="backup" />}
      </span>
      {open && <ul>{v.files.map((f) => <li key={f.path}><span>{f.path}</span><span className="num dim">{size(f.size)}</span></li>)}</ul>}
    </div>
  );
}

/** One location of a version: that it's there, its progress, or a button to get
 *  it. wanted is the version, followed by the add-on to go with it. */
function Slot({ d, wanted, side }: { d: Detail; wanted: Version[]; side: Side }) {
  const { jobs, lib, run, copy } = useApp();
  const v = wanted[0], name = side === "local" ? "Local" : "Backup";
  const other: Side = side === "local" ? "backup" : "local";
  // A finished transfer keeps showing until new details arrive, or the version
  // would look missing for a moment.
  const last = useRef<{ job: Job; d: Detail } | null>(null);
  const active = jobFor(jobs, d.id, v.label, side);
  if (active) last.current = { job: active, d };
  const ended = last.current?.d === d && v[side].state !== "full" ? jobs.find((j) => j.id === last.current!.job.id && j.state === "done") : undefined;
  const job = active ?? ended;
  if (job) {
    return <span className="slot-cell"><Transfer key={job.id} job={job} what={`Getting ${v.label} for ${placeName[side]}`} /></span>;
  }
  if (v[side].state === "full") {
    const there = lib!.state[other];
    const canCopy = v[other].state !== "full" && lib!.state.backup.online && there.online && v[other].need + 1e9 <= there.free && !jobFor(jobs, d.id, v.label, other);
    return (
      <span className="slot-cell has">
        <Stored p={v[side]} side={side} other={v[other]} item={versionItem(d.id, v)} bytes={v.size} canCopy={canCopy} short><span className="num">{size(v.size)}</span></Stored>
      </span>
    );
  }

  const place = lib!.state[side];
  const missing = wanted.filter((x) => x[side].state !== "full");
  const need = missing.reduce((n, x) => n + x[side].need, 0);
  const tight = need > 0 && need + 1e9 > place.free; // same margin as the backend
  // What the other location has is copied from there rather than downloaded.
  const near = missing.filter((x) => x[other].state === "full" && lib!.state[other].online);
  const far = missing.filter((x) => !near.includes(x));
  const stopped = jobs.find((j) => j.kind === "download" && j.model === d.id && j.label === v.label && destination(j) === side && (j.state === "paused" || j.state === "failed"));
  const resume = !!stopped || (v[side].interrupted && !near.includes(v));
  const get = async () => {
    if (stopped) { await run(Service.Resume(stopped.id)); return; }
    if (far.length) await run(Service.Download(d.id, d.commit, far[0].label, far.flatMap((x) => x.files.map((f) => f.path)), side === "backup"));
    if (near.length) copy(near.map((x) => versionItem(d.id, x)), side === "backup");
  };
  const title = !place.online ? `${placeName[side]} is not connected`
    : tight ? `Not enough space: needs ${size(need)}, ${size(place.free)} free in ${placeName[side]}`
    : resume ? `Resume download to ${placeName[side]}`
    : near.includes(v) ? `Copy from ${placeName[other]} (${size(need)})`
    : `${v[side].state === "partial" ? "Finish downloading" : "Download"} to ${placeName[side]} (${size(need)})`;
  return (
    <span className="slot-cell" title={title}>
      <button className={place.online && tight ? "small no-space" : "small"} disabled={!place.online || tight} aria-label={`${v.label}: ${title}`} onClick={get}>{name}{resume ? <Play size={12} /> : <ArrowDownToLine size={13} />}</button>
    </span>
  );
}
