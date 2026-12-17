import { useEffect, useMemo, useState } from "react";
import { ChevronDown, ChevronRight, ChevronUp, FolderOpen, Play, Search } from "lucide-react";
import { Service } from "../bindings/hfsync";
import { DetailPanel } from "./FindPage";
import type { Cached, Item, Presence } from "../bindings/hfsync/models";
import { jobFor, placeName, point, SearchField, size, Stored, Transfer, useApp, versionItem, type Side } from "./ui";

const has = (p: Presence) => p.state !== "none";
const usable = (p: Presence) => has(p) && p.state !== "unfinished";
const safe = (p: Presence) => p.state === "full" || p.state === "differs";

/** Whether copying would give the other location something it doesn't have. */
const adds = (from: Presence, to: Presence) => usable(from) &&
  (!usable(to) || to.state === "differs" || (to.state === "partial" && from.size > to.size));

/** One location's cell: what is there, and what can be done with it. */
function Cell({ model, item, side, here, there, total }: {
  model: string; item: Item; side: Side; here: Presence; there: Presence; total: number;
}) {
  const { jobs, lib, run } = useApp();
  const other: Side = side === "local" ? "backup" : "local";
  const job = jobFor(jobs, model, item.label, side);
  if (job) {
    return (
      <div className="cell">
        <Transfer key={job.id} job={job} what={`Getting ${model} for ${placeName[side]}`} />
      </div>
    );
  }
  const online = lib!.state.backup.online;
  if (!has(here) || (side === "backup" && !online)) return <div className="cell dim">–</div>;
  // Beside Resume there's no room for it; the versions below have it then.
  const canCopy = online && adds(here, there) && !here.interrupted && !jobFor(jobs, model, item.label, other);
  return (
    <div className="cell">
      <Stored p={here} side={side} other={there} item={item} bytes={Math.min(total, here.size)} canCopy={canCopy}>
        <span className="num">{size(here.size)}</span>
        {here.state === "differs" && <span className="note">Different version</span>}
        {(here.state === "partial" || here.state === "unfinished") && !here.interrupted && <span className="note">Incomplete</span>}
      </Stored>
      {here.interrupted && <button className="small" title="Resume the interrupted download" onClick={() => run(Service.ResumeInterrupted(model))}><Play size={12} />Resume</button>}
    </div>
  );
}

function Row({ m, open, toggle, picked, pick, current, show }: {
  m: Cached; open: boolean; toggle: () => void; picked: boolean; pick: () => void; current: boolean; show: () => void;
}) {
  const [owner, name] = m.id.includes("/") ? m.id.split("/") : ["", m.id];
  const main = m.versions.filter((v) => v.kind !== "extra" && v.key !== "main"); // "Full model" says nothing here
  const whole: Item = { id: m.id, label: "", paths: [] };
  const total = Math.max(m.local.size, m.backup.size);
  return (
    <>
      <div className="row model" role="row" onMouseEnter={() => point(m.id)} onMouseLeave={() => point(null)} aria-current={current} onClick={(e) => { if (!(e.target as Element).closest("button, input")) show(); }}>
        <input type="checkbox" checked={picked} onChange={pick} aria-label={`Select ${m.id}`} />
        <button className="icon expand" onClick={toggle} aria-expanded={open} aria-label={`Versions of ${name} you have`} title="Versions you have">
          <ChevronRight size={14} className={open ? "turn" : ""} />
        </button>
        <button className="name" onClick={show} title={m.id}>
          <span className="title"><b>{name}</b>
            <span className="meta"><small>{owner}</small>{main.slice(0, 3).map((v) => <span className="tag" key={v.key}>{v.kind === "vision" ? "Vision" : v.label}</span>)}{main.length > 3 && <span className="tag">{main.length - 3} more</span>}</span></span>
        </button>
        <Cell model={m.id} item={whole} side="local" here={m.local} there={m.backup} total={total} />
        <Cell model={m.id} item={whole} side="backup" here={m.backup} there={m.local} total={total} />
      </div>
      {open && (
        <div className="versions">
          {m.versions.map((v) => (
            <div className="row sub" role="row" key={v.key}>
              <span /><span />
              <span className="version"><b>{v.label}</b><small>{v.kind === "vision" ? "Vision add-on" : v.format}, {v.files.length} {v.files.length === 1 ? "file" : "files"}</small></span>
              <Cell model={m.id} item={versionItem(m.id, v)} side="local" here={v.local} there={v.backup} total={v.size} />
              <Cell model={m.id} item={versionItem(m.id, v)} side="backup" here={v.backup} there={v.local} total={v.size} />
            </div>
          ))}
          <div className="row sub links"><span /><span /><span>
            {has(m.local) && <button className="link" onClick={() => Service.Reveal(m.id, false)}><FolderOpen size={13} /> Show in Local Cache</button>}
            {has(m.backup) && <button className="link" onClick={() => Service.Reveal(m.id, true)}><FolderOpen size={13} /> Show in Backup</button>}
            <MoreVersions id={m.id} />
          </span></div>
        </div>
      )}
    </>
  );
}

function MoreVersions({ id }: { id: string }) {
  const { goFind } = useApp();
  return <button className="link" onClick={() => goFind(id)}><Search size={13} /> Find other versions</button>;
}

export function LibraryPage() {
  const { lib, copy, askDelete } = useApp();
  // Both on: everything. Only Local: what still needs a backup. Only Backup: what is in it.
  const [on, setOn] = useState<Record<Side, boolean>>({ local: true, backup: true });
  const [by, setBy] = useState<{ column: "name" | Side; down: boolean }>({ column: "name", down: false });
  const [text, setText] = useState("");
  const [open, setOpen] = useState<Set<string>>(new Set());
  const [picked, setPicked] = useState<Set<string>>(new Set());
  const [model, setModel] = useState<string[]>([]);
  useEffect(() => () => point(null), []);
  const flip = (set: Set<string>, id: string) => { const s = new Set(set); if (!s.delete(id)) s.add(id); return s; };

  const found = useMemo(() => (lib?.models ?? []).filter((m) => {
    if (text && !m.id.toLowerCase().includes(text.toLowerCase())) return false;
    if (on.local && on.backup) return true;
    if (on.local) return has(m.local) && m.backup.state !== "full";
    return on.backup && has(m.backup);
  }), [lib, on, text]);
  const shown = useMemo(() => {
    const { column, down } = by;
    const name = (m: Cached) => m.id.split("/").pop()!;
    return [...found].sort((a, b) => {
      const c = name(a).localeCompare(name(b), undefined, { numeric: true });
      if (column === "name") return down ? -c : c;
      const x = a[column].size, y = b[column].size; // bytes
      if (!x || !y) return (x ? -1 : y ? 1 : 0) || c; // absent models always last
      return (down ? y - x : x - y) || c;
    });
  }, [found, by]);
  const header = (column: "name" | Side, label: string) => {
    const active = by.column === column;
    return (
      <button className={column} aria-pressed={active} aria-label={column === "name" ? "Sort by name" : `Sort by size in ${label}`}
        onClick={() => setBy({ column, down: active ? !by.down : column !== "name" })}>
        {label}{active && (by.down ? <ChevronDown size={12} /> : <ChevronUp size={12} />)}
      </button>
    );
  };
  const chosen = shown.filter((m) => picked.has(m.id));
  if (!lib) return <div className="empty">Reading your models…</div>;

  const items = (ms: Cached[]): Item[] => ms.map((m) => ({ id: m.id, label: "", paths: [] }));
  const toBack = chosen.filter((m) => usable(m.local) && m.backup.state !== "full");
  const toMac = chosen.filter((m) => usable(m.backup) && m.local.state !== "full");
  const onMac = chosen.filter((m) => has(m.local));
  const onBack = chosen.filter((m) => has(m.backup));
  const remove = (ms: Cached[], side: Side) => askDelete(items(ms), side,
    ms.filter((m) => !safe(side === "local" ? m.backup : m.local)).map((m) => m.id),
    ms.reduce((n, m) => n + (side === "local" ? m.local.size : m.backup.size), 0));
  const online = lib.state.backup.online;
  const empty = !lib.models.length ? "No models yet. Use Find Models to download one."
    : !on.local && !on.backup ? "Turn on Local or Backup to see models."
    : text ? "No models match your search."
    : on.local ? "Everything in Local Cache is backed up."
    : online ? "Nothing in Backup yet." : "Backup is not connected.";

  return (
    <section className="page">
      <header>
        <h1>Library</h1>
        <SearchField value={text} set={setText} placeholder="Search your models" />
        <div className="toggles" role="group" aria-label="Show models in">
          {(["local", "backup"] as Side[]).map((side) => (
            <button key={side} aria-pressed={on[side]} onClick={() => setOn({ ...on, [side]: !on[side] })}>
              {side === "local" ? "Local" : "Backup"}
            </button>
          ))}
        </div>
      </header>
      <div className="split">
      <div className="scroll">
        <div className="row head" role="row">
          <input type="checkbox" aria-label="Select all" checked={shown.length > 0 && chosen.length === shown.length}
            onChange={() => setPicked(chosen.length === shown.length ? new Set() : new Set(shown.map((m) => m.id)))} />
          <span />{header("name", "Model")}{header("local", placeName.local + (lib.state.local.online ? "" : " (not connected)"))}{header("backup", placeName.backup + (online ? "" : " (not connected)"))}
        </div>
        {shown.map((m) => <Row key={m.id} m={m} open={open.has(m.id)} toggle={() => setOpen(flip(open, m.id))}
          picked={picked.has(m.id)} pick={() => setPicked(flip(picked, m.id))}
          current={model[0] === m.id} show={() => setModel([m.id])} />)}
        {shown.length === 0 && <div className="empty">{empty}</div>}
      </div>
      <DetailPanel model={model} setModel={setModel} />
      </div>
      {chosen.length > 0 && (
        <footer className="actions">
          <span>{chosen.length} selected</span>
          {online && toBack.length > 0 && <button className="good" onClick={() => copy(items(toBack), true)}>Copy {toBack.length} to Backup</button>}
          {online && toMac.length > 0 && <button className="good" onClick={() => copy(items(toMac), false)}>Copy {toMac.length} to Local</button>}
          <span className="grow" />
          {onMac.length > 0 && <button className="danger" onClick={() => remove(onMac, "local")}>Delete from {placeName.local}…</button>}
          {online && onBack.length > 0 && <button className="danger" onClick={() => remove(onBack, "backup")}>Delete from {placeName.backup}…</button>}
          <button onClick={() => setPicked(new Set())}>Clear</button>
        </footer>
      )}
    </section>
  );
}
