// Who else has the drawing open, as Excalidraw shows them in it, and as the bar above it does.
import type { Collaborator, SocketId } from "@excalidraw/excalidraw/types";
import { t } from "../i18n";
import type { Peer } from "./connection";

/** The colours are Excalidraw's: one of 37 hues, by a sum over the characters of an id (its getClientColor). */
const HUES = 37;

/** A person's hue. The numbers follow one another, and the hues of those next to each other are far apart. */
const hueOf = (who: number) => (who * 11) % HUES;

/** An id that Excalidraw gives a hue: a single character. */
export const idOf = (hue: number) => String.fromCharCode(HUES * 2 + hue);

const colorOf = (who: number) => `hsl(${hueOf(who) * 10}, 100%, 83%)`;

const nameOf = (p: Peer) => p.name.trim() || t.drawings.somebody;
const short = (name: string) => (name.length > 40 ? `${name.slice(0, 39)}…` : name);

/** Everyone else in the drawing, for Excalidraw: their cursors with their names, and what they have selected. */
export const collaborators = (peers: readonly Peer[]) =>
	new Map<SocketId, Collaborator>(
		peers.map((p) => [
			String(p.id) as SocketId,
			{
				id: idOf(hueOf(p.who)),
				username: short(nameOf(p)),
				pointer: p.at && { x: p.at.x, y: p.at.y, tool: p.at.tool },
				button: p.at?.down ? "down" : "up",
				selectedElementIds: Object.fromEntries(p.selected.map((id) => [id, true as const])),
			},
		]),
	);

/** Each other person once, however many windows they have the drawing open in. */
export const persons = (peers: readonly Peer[]) => [...new Map(peers.filter((p) => !p.self).map((p) => [p.who, p])).values()];

const FEW = 4;

/** The people in the bar: the first ones by their initial, and how many more there are. */
export function People({ peers }: { peers: readonly Peer[] }) {
	const all = persons(peers);
	if (all.length === 0) return null;
	const some = all.length > FEW + 1 ? all.slice(0, FEW) : all;
	const more = all.slice(some.length);
	const chip = "flex size-6 items-center justify-center rounded-full border-2 border-card text-xs font-semibold text-black";
	return (
		<ul aria-label={t.drawings.alsoHere} className="flex shrink-0 -space-x-1.5">
			{some.map((p) => (
				<li key={p.who} title={nameOf(p)} className={chip} style={{ backgroundColor: colorOf(p.who) }}>
					<span aria-hidden="true">{[...nameOf(p)][0]?.toUpperCase()}</span>
					<span className="sr-only">{nameOf(p)}</span>
				</li>
			))}
			{more.length > 0 && (
				<li title={more.map(nameOf).join("\n")} className={`${chip} w-auto min-w-6 bg-muted px-1 text-foreground`}>
					<span aria-hidden="true">+{more.length}</span>
					<span className="sr-only">{more.map(nameOf).join(", ")}</span>
				</li>
			)}
		</ul>
	);
}
