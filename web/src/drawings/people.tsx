// Who else has the drawing open, as Excalidraw shows them in it, and as the bar above it does: there one can follow them.
import type { Collaborator, SocketId } from "@excalidraw/excalidraw/types";
import { Eye, X } from "lucide-react";
import { useId } from "react";
import { t } from "../i18n";
import { useNarrow } from "../narrow";
import type { Peer } from "./connection";

/** The colours are Excalidraw's: one of 37 hues, by a sum over the characters of an id (its getClientColor). */
const HUES = 37;

/** A person's hue. The numbers follow one another, and the hues of those next to each other are far apart. */
const hueOf = (who: number) => (who * 11) % HUES;

/** An id that Excalidraw gives a hue: a single character. */
export const idOf = (hue: number) => String.fromCharCode(HUES * 2 + hue);

const colorOf = (who: number) => `hsl(${hueOf(who) * 10}, 100%, 83%)`;

/** What Excalidraw calls a window. */
export const socketOf = (p: Peer) => String(p.id) as SocketId;

export const short = (name: string) => (name.length > 40 ? `${name.slice(0, 39)}…` : name);

/** Everyone else in the drawing, for Excalidraw: their cursors with their names, and what they have selected. */
export const collaborators = (peers: readonly Peer[]) =>
	new Map<SocketId, Collaborator>(
		peers.map((p) => [
			socketOf(p),
			{
				id: idOf(hueOf(p.who)),
				username: short(p.name),
				pointer: p.at && { x: p.at.x, y: p.at.y, tool: p.at.tool },
				button: p.at?.down ? "down" : "up",
				selectedElementIds: Object.fromEntries(p.selected.map((id) => [id, true as const])),
			},
		]),
	);

/** Each other person once, however many windows they have the drawing open in. */
export const persons = (peers: readonly Peer[]) => [...new Map(peers.filter((p) => !p.self).map((p) => [p.who, p])).values()];

const FEW = 4;
const chip = "flex size-6 items-center justify-center rounded-full border-2 border-card text-xs font-semibold text-black";

function Initial({ peer, followed = false }: { peer: Peer; followed?: boolean }) {
	return (
		<span aria-hidden="true" className={`${chip} ${followed ? "ring-2 ring-foreground" : ""}`} style={{ backgroundColor: colorOf(peer.who) }}>
			{[...peer.name][0]?.toUpperCase()}
		</span>
	);
}

type Following = {
	/** The person whose view this page follows. */
	followed: Peer | null;
	/** Follows a window, or nobody (null). */
	follow: (id: number | null) => void;
};

/**
 * The people in the bar: the first ones by their initial, and how many more there are. A click on one follows what they
 * see, and another stops it. On a phone, where the initials are too small to be touched, they open the list.
 */
export function People({ peers, followed, follow }: { peers: readonly Peer[] } & Following) {
	const narrow = useNarrow();
	const list = useId();
	const all = persons(peers);
	if (all.length === 0) return null;
	const some = all.length > FEW + 1 ? all.slice(0, FEW) : all;
	const more = all.length - some.length;
	const isFollowed = (p: Peer) => p.who === followed?.who;
	const toggle = (p: Peer) => follow(isFollowed(p) ? null : p.id);
	const others = more > 0 && <span className={`${chip} w-auto min-w-6 bg-muted px-1 text-foreground`}>+{more}</span>;
	return (
		<>
			{narrow ? (
				<button type="button" popoverTarget={list} aria-label={t.drawings.alsoHere} className="flex shrink-0 -space-x-1.5 rounded-full py-2">
					{some.map((p) => (
						<Initial key={p.who} peer={p} followed={isFollowed(p)} />
					))}
					{others}
				</button>
			) : (
				<ul aria-label={t.drawings.alsoHere} className="flex shrink-0 -space-x-1.5">
					{some.map((p) => (
						<li key={p.who} title={p.watches ? p.name : isFollowed(p) ? t.drawings.stopFollowing : t.drawings.follow(p.name)}>
							{p.watches ? (
								<>
									<Initial peer={p} />
									<span className="sr-only">{p.name}</span>
								</>
							) : (
								<button type="button" aria-pressed={isFollowed(p)} aria-label={t.drawings.follow(p.name)} onClick={() => toggle(p)} className="block rounded-full">
									<Initial peer={p} followed={isFollowed(p)} />
								</button>
							)}
						</li>
					))}
					{others && (
						<li>
							<button type="button" popoverTarget={list} aria-label={t.drawings.everyone(all.length)} title={t.drawings.everyone(all.length)} className="block rounded-full">
								{others}
							</button>
						</li>
					)}
				</ul>
			)}
			<div id={list} popover="auto" className="fixed inset-auto top-12 right-2 m-0 max-h-[70dvh] w-64 max-w-[calc(100vw-1rem)] overflow-y-auto rounded-md border border-border bg-card p-1 text-sm text-foreground shadow-lg">
				<p className="px-2 pt-1 pb-2 text-xs text-muted-foreground">{t.drawings.clickToFollow}</p>
				<ul>
					{all.map((p) => (
						<li key={p.who}>
							{p.watches ? (
								<span className="flex items-center gap-2 px-2 py-1.5 text-muted-foreground">
									<Initial peer={p} />
									<span className="min-w-0 truncate">{p.name}</span>
								</span>
							) : (
								<button
									type="button"
									aria-pressed={isFollowed(p)}
									popoverTarget={list}
									popoverTargetAction="hide"
									onClick={() => toggle(p)}
									className="flex w-full items-center gap-2 rounded-md px-2 py-1.5 text-left hover:bg-muted max-md:py-2.5"
								>
									<Initial peer={p} />
									<span className="min-w-0 flex-1 truncate">{p.name}</span>
									{isFollowed(p) && <Eye aria-hidden className="size-4 shrink-0" />}
								</button>
							)}
						</li>
					))}
				</ul>
			</div>
		</>
	);
}

/** Says whose view this page follows, and stops it. */
export function FollowingNote({ followed, follow }: Following) {
	if (!followed) return null;
	return (
		<button
			type="button"
			onClick={() => follow(null)}
			title={t.drawings.stopFollowing}
			className="flex h-7 min-w-0 items-center gap-1.5 rounded-full bg-muted px-2.5 text-xs font-medium hover:bg-accent"
		>
			<Eye aria-hidden className="size-3.5 shrink-0" />
			<span className="min-w-0 max-w-40 truncate">{t.drawings.following(followed.name)}</span>
			<X aria-hidden className="size-3.5 shrink-0" />
			<span className="sr-only">{t.drawings.stopFollowing}</span>
		</button>
	);
}
