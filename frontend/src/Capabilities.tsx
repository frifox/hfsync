import { ArrowRight, Box, Eye, Image, Mic, Shapes, Type, Video, Volume2, Waypoints, type LucideIcon } from "lucide-react";

type Ability = "text" | "see" | "draw" | "hear" | "speak" | "video" | "three" | "any" | "search";
const icons: Record<Ability, LucideIcon> = { text: Type, see: Eye, draw: Image, hear: Mic, speak: Volume2, video: Video, three: Box, any: Shapes, search: Waypoints };
/** What an icon means for something taken in, and for something produced. */
const meaning: Record<Ability, [string, string]> = {
  text: ["Reads text", "Writes text"], see: ["Reads images", ""], draw: ["", "Makes images"], hear: ["Understands audio", ""], speak: ["", "Makes speech or sound"],
  video: ["Understands video", "Makes video"], three: ["Reads 3D models", "Makes 3D models"], any: ["Handles several types, such as text, images and audio", ""], search: ["For search and similarity", ""],
};

const taken: Record<string, Ability> = { text: "text", image: "see", audio: "hear", speech: "hear", video: "video", "3d": "three", any: "any" };
const made: Record<string, Ability> = { text: "text", image: "draw", audio: "speak", speech: "speak", video: "video", "3d": "three", any: "any" };
/** Tasks whose names don't read "x to y". */
const others: [Ability[], string[]][] = [
  [["text"], ["text generation", "text2text generation", "question answering", "summarization", "translation", "fill mask", "text classification", "token classification", "zero shot classification", "table question answering"]],
  [["search"], ["feature extraction", "sentence similarity", "text ranking", "image feature extraction", "visual document retrieval"]],
  [["see"], ["image classification", "object detection", "image segmentation", "depth estimation", "zero shot image classification", "zero shot object detection", "keypoint detection", "keypoint matching", "mask generation"]],
  [["text", "see"], ["visual question answering", "document question answering"]],
  [["hear"], ["audio classification", "voice activity detection"]],
  [["video"], ["video classification"]],
];

/** Reads a Hugging Face task, such as "image text to text". */
export function abilities(task: string): { takes: Ability[]; makes: Ability[] } {
  const none = { takes: [], makes: [] };
  if (task === "automatic speech recognition") return { takes: ["hear"], makes: ["text"] };
  if (task === "unconditional image generation") return { takes: [], makes: ["draw"] };
  const known = others.find(([, names]) => names.includes(task));
  if (known) return { takes: known[0], makes: [] };
  const [from, to, more] = task.split(" to ");
  if (!to || more) return none;
  // Text first, as most models take it.
  const takes = from.split(" ").map((w) => taken[w]).sort((a, b) => Number(b === "text") - Number(a === "text"));
  const makes = to.split(" ").map((w) => made[w]);
  if ([...takes, ...makes].includes(undefined as never)) return none;
  // Everything that chats answers in text, and any-to-any says it all already.
  if (takes.includes("any") || (takes.includes("text") && makes.join() === "text")) return { takes, makes: [] };
  return { takes, makes };
}

const tasks = [...others.flatMap(([, names]) => names), "automatic speech recognition", "unconditional image generation", "any to any",
  "text to image", "text to speech", "text to audio", "text to video", "text to 3d", "image to text", "image to image", "image to video", "image to 3d",
  "image text to text", "image text to image", "image text to video", "audio to audio", "audio text to text", "video to video", "video text to text"];

/** Capabilities to filter by, in the order of their menu. */
export const choices: { id: Ability; name: string; icon: LucideIcon }[] = [
  { id: "text", name: "Text" }, { id: "see", name: "Reads images" }, { id: "draw", name: "Makes images" }, { id: "hear", name: "Understands audio" },
  { id: "speak", name: "Makes speech or sound" }, { id: "video", name: "Video" }, { id: "three", name: "3D" }, { id: "any", name: "Several types" },
  { id: "search", name: "Search and similarity" },
].map((c) => ({ ...c, id: c.id as Ability, icon: icons[c.id as Ability] }));

/** The tasks that have any of these capabilities; none if that is all of them. */
export function tasksFor(picked: string[]): string[] {
  if (picked.length === 0 || picked.length === choices.length) return [];
  return tasks.filter((t) => {
    const { takes, makes } = abilities(t);
    return takes.some((a) => picked.includes(a)) || makes.some((a) => a !== "text" && picked.includes(a));
  });
}

/** Width of a model's buttons, for a column that just fits them (see .abilities). */
export function stripWidth(task: string): number {
  const { takes, makes } = abilities(task), n = takes.length + makes.length;
  if (n === 0) return 0;
  return makes.length && takes.length ? 12 + n * 14 + 11 + n * 4 : n * 26 - 1;
}

/** A model's capabilities: a joined button for each thing it takes, or one
 *  button for a model that turns one thing into another. Empty if unknown. */
export function Capabilities({ task }: { task: string }) {
  const { takes, makes } = abilities(task);
  const draw = (a: Ability) => { const Icon = icons[a]; return <Icon key={a} size={14} />; };
  if (takes.length && makes.length) {
    const label = [...takes.map((a) => meaning[a][0]), ...makes.map((a) => meaning[a][1])].map((l, i) => (i ? l[0].toLowerCase() + l.slice(1) : l)).join(", ");
    return <span className="abilities"><span><i className="turns" role="img" aria-label={label} title={label}>{takes.map(draw)}<ArrowRight className="to" size={11} />{makes.map(draw)}</i></span></span>;
  }
  const part = (a: Ability, label: string) => <i key={a} role="img" aria-label={label} title={label}>{draw(a)}</i>;
  return (
    <span className="abilities">
      {takes.length + makes.length > 0 && <span>{takes.map((a) => part(a, meaning[a][0]))}{makes.map((a) => part(a, meaning[a][1]))}</span>}
    </span>
  );
}
