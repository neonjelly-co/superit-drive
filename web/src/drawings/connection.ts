// An open drawing's connection to the Drive: what is drawn here goes to the room the Drive keeps for the drawing, and
// what others draw comes from it (internal/drawings; the messages are in message.go there). It knows nothing of the page
// or of Excalidraw: the drawing is behind Canvas.
//
// `known` is what the Drive has, as far as this side can tell: each element's version. Whatever the canvas has newer
// than that is sent. So nothing has to be remembered while there is no connection: when there is one again the Drive
// says what it has, and the same comparison finds what it lacks.
//
// One thing the comparison alone would get wrong: a shape that is here and that the Drive does not know. Either it is
// lost there (the Drive was killed before it was saved) or was never there, and is to be sent; or somebody deleted it
// while there was no connection, and nobody remembers: a file does not say what was deleted, and a room only does for
// as long as it is open. `file` tells them apart: what the file held for sure when the Drive said "saved" last. Of a
// shape that the file held just as it is here, and that is not in the drawing any more, it is known that it was
// deleted, and it is here too. One that was changed here since then stays, and goes back into the drawing: it is work
// that somebody would lose.
//
// All of that is about one drawing that only the Drive writes. When something else has written the file, the drawing in
// it has nothing to do with the one here: comparing the two would put the old one into the new one, or delete what the
// new one never had. The Drive names each such line of a drawing (internal/drawings/lines.go), and when it comes back
// with another one, it is over here: what was drawn can be downloaded, and the file opened again from the start.

/** An element of a drawing, as far as this side reads it. */
export type Element = {
	readonly id: string;
	readonly version: number;
	readonly versionNonce: number;
	readonly isDeleted?: boolean;
	readonly fileId?: string | null;
};
/** An image of a drawing, as the file has it. */
export type Image = { readonly id: string; readonly dataURL: string };
/** The settings that belong to the drawing. */
export type Settings = { readonly [key: string]: unknown };

/** Where somebody points in the drawing. */
export type Pointer = { readonly x: number; readonly y: number; readonly tool: "pointer" | "laser"; readonly down: boolean };
/** The part of the drawing that a window shows. */
export type View = { readonly x: number; readonly y: number; readonly width: number; readonly height: number };
/** Another window that has the drawing open. who is the person, name what the Drive calls them. */
export type Peer = {
	readonly id: number;
	readonly who: number;
	/** Whether it is this person's own. */
	readonly self: boolean;
	readonly name: string;
	/** Whether they only watch, from outside: nobody sees where they point, and they cannot be followed. */
	readonly watches: boolean;
	readonly at?: Pointer;
	readonly selected: readonly string[];
};

export type Canvas = {
	/** Shows the drawing that was opened, the first time. */
	open(elements: Element[], settings: Settings): void;
	/** Puts what others drew into the drawing. */
	merge(elements: Element[], settings: Settings): void;
	/** Every element of the drawing, those deleted since it was opened with isDeleted. */
	elements(): readonly Element[];
	settings(): Settings;
	/** Whether an element is nothing yet: one that is only being started. */
	unfinished(e: Element): boolean;
	image(id: string): Image | undefined;
	addImage(image: Image): void;
	/** Shows who else is there now, where they point and what they have selected. */
	others(peers: readonly Peer[]): void;
	/** Tells whose view this page follows now. */
	following(peer: Peer | null): void;
	/** Shows the part of the drawing that the one who is followed shows. */
	show(view: View): void;
};

/** Why the Drive ended it, or does not take or save something (internal/drawings/message.go). */
export type Reason = string;

export type Status = {
	/**
	 * "opening" until the drawing is there; "open"; "lost" while the connection is gone, and is being tried again; and
	 * "ended" when it will not be.
	 */
	phase: "opening" | "open" | "lost" | "ended";
	/** Why, when it ended or was lost: a reason of the Drive's, or a refusal in words for the person (message). */
	why?: Reason;
	message?: string;
	name: string;
	canChange: boolean;
	/** What was drawn here that the Drive does not have. */
	unsent: boolean;
	/** The file: "saved" holds what the Drive has, "waiting" will, "failed" could not be written (saveWhy). */
	save: "saved" | "waiting" | "failed";
	saveWhy?: Reason;
	/** When the file was replaced: what the drawing was saved as, beside it; or why that could not be done (yet). */
	copy?: string;
	copyWhy?: Reason;
	/** Set when the Drive does not take something that is drawn here: "full" or "invalid". For a viewer unsent says it. */
	refused?: Reason;
};

/** How the connection reaches the Drive. */
export type Drive = {
	/** Asks whether the drawing can be opened: throws with status and message when it cannot. */
	ask(): Promise<{ name: string; canWrite: boolean }>;
	connect(): WebSocket;
};

/** Times in milliseconds. */
export const usual = {
	/** What changes within this is sent together. */
	together: 100,
	/** Without a sign from the Drive that long while it owes an answer, the connection counts as gone. */
	silence: 15_000,
	/** The first wait before trying again; it doubles up to the longest. */
	again: 1_000,
	longest: 30_000,
	/** How long an element waits for its image. */
	image: 10_000,
	/** The least time between two messages of where this person points, and of what part of the drawing they see; and
	 * between two that this page takes in: of others' pointers, of what they draw, and of what the one followed sees. */
	point: 50,
	look: 30,
	pointers: 50,
	changes: 30,
	views: 30,
	/** How long somebody who is followed may be gone, as when their connection is lost for a moment. */
	away: 10_000,
};

/** As many selected elements are told to others; of more, none (maxSelected in internal/drawings/message.go). */
const SELECTED = 200;
/** With more than so much still on its way out, nobody is told where this person points. */
const CROWDED = 4096;

/** The most elements' bytes sent in one message, and how many messages go without an answer. */
const BATCH = 256 << 10;
const AHEAD = 4;

/** Reasons that pass: the same drawing can be opened again in a while. */
const PASSING = new Set<Reason>(["busy", "storage", "restarting", "broken"]);

type Known = { version: number; nonce: number };
const newer = (e: Element, than: Known | undefined) =>
	!than || e.version > than.version || (e.version === than.version && e.versionNonce < than.nonce);
const knownOf = (e: Element): Known => ({ version: e.version, nonce: e.versionNonce });
/** Whether the copy a of an element stands against the copy b: Excalidraw's rule, and the Drive's (internal/drawings). */
export const stands = (a: Element, b: Element) => newer(a, knownOf(b));
const isNumber = (v: unknown): v is number => typeof v === "number" && Number.isFinite(v);
const isObject = (v: unknown): v is Record<string, unknown> => typeof v === "object" && v !== null && !Array.isArray(v);

export class Connection {
	status: Status = { phase: "opening", name: "", canChange: false, unsent: false, save: "saved" };

	private ws: WebSocket | null = null;
	private disposed = false;
	private opened = false;
	/** Whether the first message, the whole drawing, came over this connection. */
	private ready = false;
	/** The drawing's line, as the Drive named it. */
	private line: string | undefined;
	private tries = 0;
	/** When the Drive last said something, or something last went out to it, while it owed an answer. */
	private lastWord = 0;
	private left = 0;

	private known = new Map<string, Known>();
	private file = new Map<string, Known>();
	private knownSettings: Settings = {};
	/** Images the Drive has, or that are on their way to it. */
	private there = new Set<string>();
	private sentImages: string[] = [];
	private refusedImages = new Set<string>();
	private wanted = new Set<string>();
	/** Changes not yet answered: the elements in each, by its number, with what the Drive had of them before. */
	private sent = new Map<number, Map<string, Known | undefined>>();
	private n = 0;
	/** What the Drive refused, by element ("" for the settings), until it takes it after all. */
	private refused = new Map<string, Reason>();
	/** When an element began to wait for its image. */
	private waiting = new Map<string, number>();
	/** Others' elements the canvas did not take, because the one here was being changed. */
	private later = new Map<string, Element>();
	private limits = { message: 1 << 20, image: 8 << 20 };

	private peers = new Map<number, Peer>();
	/** Where this person points and what they have selected, and what of it the Drive has not been told. */
	private at: Pointer | null = null;
	private selected: readonly string[] = [];
	private toPoint = { at: false, selected: false };
	private pointed = 0;
	private pointing: ReturnType<typeof setTimeout> | undefined;

	/** Whether somebody follows this page, what part of the drawing it shows, and whether they were told of that. */
	private followed = false;
	private view: View | null = null;
	private toView = false;
	private looked = 0;
	private looking: ReturnType<typeof setTimeout> | undefined;
	/** Whom this page follows: a person, and the window of theirs, or null while they are gone. */
	private whom: { who: number; name: string; id: number | null } | null = null;
	private away: ReturnType<typeof setTimeout> | undefined;
	/** Whether this person only watches, from outside: the Drive tells nobody where they point. */
	private quiet = false;

	private pushing: ReturnType<typeof setTimeout> | undefined;
	private retrying: ReturnType<typeof setTimeout> | undefined;
	private readonly watching: ReturnType<typeof setInterval>;

	constructor(
		private readonly drive: Drive,
		private readonly canvas: Canvas,
		private readonly changed: (status: Status) => void,
		private readonly times = usual,
	) {
		this.watching = setInterval(() => this.watch(), times.silence / 5);
		void this.connect();
	}

	/** Something may have been drawn: called as often as it likes. */
	touched() {
		if (this.disposed || !this.opened) return;
		this.pushing ??= setTimeout(() => this.push(), this.times.together);
		if (!this.status.unsent && this.lacks()) this.say({ unsent: true });
	}

	/** This person points somewhere, or nowhere (null): called as often as it likes. */
	point(at: Pointer | null) {
		if (at === this.at) return;
		this.at = at;
		this.toPoint.at = true;
		this.tellPointer();
	}

	/** This person has selected something else. */
	select(ids: readonly string[]) {
		const now = ids.length > SELECTED ? [] : ids;
		if (now.length === this.selected.length && now.every((id, i) => id === this.selected[i])) return;
		this.selected = now;
		this.toPoint.selected = true;
		this.tellPointer();
	}

	private tellPointer() {
		this.pointing ??= setTimeout(
			() => {
				this.pointing = undefined;
				const { at, selected } = this.toPoint;
				// Alone, it is told to whoever comes.
				if (!this.ws || !this.ready || this.quiet || this.peers.size === 0 || !(at || selected)) return;
				this.pointed = Date.now();
				if (this.ws.bufferedAmount > CROWDED) {
					this.tellPointer();
					return;
				}
				this.toPoint = { at: false, selected: false };
				this.ws.send(JSON.stringify({ type: "pointer", ...this.at, ...(selected ? { selected: this.selected } : {}) }));
			},
			Math.max(0, this.pointed + this.times.point - Date.now()),
		);
	}

	/** Follows the view of a window from now on, or nobody's (null). */
	follow(id: number | null) {
		const peer = id === null ? null : this.peers.get(id);
		if (peer === undefined || peer?.watches || peer?.self || peer?.who === this.whom?.who) return;
		this.stopWaiting();
		this.whom = peer && { who: peer.who, name: peer.name, id: peer.id };
		this.tellFollowing();
	}

	/** This page shows that part of the drawing: called as often as it likes. */
	sees(view: View) {
		const before = this.view;
		if (before && (["x", "y", "width", "height"] as const).every((k) => before[k] === view[k])) return;
		this.view = view;
		// Whoever looks elsewhere while the one they followed is gone does not want to be taken back to them.
		if (this.whom?.id === null && before && (before.x !== view.x || before.y !== view.y)) this.follow(null);
		if (!this.followed) return;
		this.toView = true;
		this.tellView();
	}

	private tellView() {
		this.looking ??= setTimeout(
			() => {
				this.looking = undefined;
				if (!this.ws || !this.ready || !this.followed || !this.toView) return;
				this.looked = Date.now();
				if (this.ws.bufferedAmount > CROWDED) {
					this.tellView();
					return;
				}
				this.toView = false;
				this.ws.send(JSON.stringify({ type: "view", ...this.view }));
			},
			Math.max(0, this.looked + this.times.look - Date.now()),
		);
	}

	private tellFollowing() {
		const id = this.whom?.id ?? undefined;
		if (this.ws && this.ready) this.ws.send(JSON.stringify({ type: "follow", id }));
		this.canvas.following((id !== undefined && this.peers.get(id)) || null);
	}

	private stopWaiting() {
		clearTimeout(this.away);
		this.away = undefined;
	}

	/** Those who are there changed: the one who is followed may be gone, or back under another number. */
	private stillFollowing() {
		const whom = this.whom;
		if (!whom || (whom.id !== null && this.peers.get(whom.id)?.watches === false)) return;
		const windows = [...this.peers.values()].filter((p) => p.who === whom.who && p.name === whom.name && !p.watches);
		const id = windows.at(-1)?.id ?? null;
		if (id !== null) this.stopWaiting();
		else this.away ??= setTimeout(() => this.follow(null), this.times.away);
		if (id === whom.id) return;
		this.whom = { ...whom, id };
		this.tellFollowing();
	}

	/** Tries at once, as when the network is back. */
	retry() {
		if (this.disposed || this.status.phase !== "lost" || this.ws || !this.retrying) return;
		clearTimeout(this.retrying);
		void this.connect();
	}

	/** Whether closing the page now would lose something. */
	wouldLose(): boolean {
		const unsaved = this.status.phase === "ended" ? this.status.save !== "saved" : this.status.save === "failed";
		return this.opened && (unsaved || this.lacks());
	}

	/** Ends it: what was drawn in the last moment is sent first. */
	dispose() {
		if (this.disposed) return;
		if (this.opened) this.push();
		this.disposed = true;
		clearTimeout(this.pushing);
		clearTimeout(this.pointing);
		clearTimeout(this.looking);
		this.stopWaiting();
		clearTimeout(this.retrying);
		clearInterval(this.watching);
		this.ws?.close(1000);
		this.ws = null;
	}

	private say(news: Partial<Status>) {
		const next = { ...this.status, ...news };
		const same = (Object.keys(next) as (keyof Status)[]).every((k) => next[k] === this.status[k]);
		this.status = next;
		if (!same && !this.disposed) this.changed(next);
	}

	private async connect() {
		this.retrying = undefined;
		try {
			// A browser says nothing of why a WebSocket was refused, so it is asked for first.
			const { name } = await this.drive.ask();
			if (this.disposed) return;
			this.say({ name });
			const ws = this.drive.connect();
			ws.binaryType = "arraybuffer";
			this.ws = ws;
			this.ready = false;
			this.lastWord = Date.now();
			ws.onmessage = (e: MessageEvent) => {
				if (this.ws !== ws) return;
				this.lastWord = Date.now();
				try {
					if (typeof e.data === "string") this.hear(JSON.parse(e.data));
					else this.gotImage(JSON.parse(new TextDecoder().decode(e.data as ArrayBuffer)));
				} catch (error) {
					console.error("a message from the Drive could not be used", error);
				}
			};
			ws.onclose = (e: CloseEvent) => {
				if (this.ws === ws) this.over(e.code === 1006 ? "" : e.reason);
			};
		} catch (error) {
			if (this.disposed) return;
			const { status, message } = error as { status?: number; message?: string };
			// 404: gone, or no longer theirs. 409: no drawing. Anything else may pass.
			if (status === 404 || status === 409 || status === 403) this.end({ message });
			else this.lose({ message });
		}
	}

	/** The connection is gone, for a reason if the Drive gave one. */
	private over(why: Reason) {
		const ws = this.ws;
		this.ws = null;
		ws?.close();
		// Replaced before it was ever shown here, it only has to be opened once more.
		const passes = PASSING.has(why) || (why === "replaced" && !this.opened);
		if (why && !passes) this.end({ why, message: undefined });
		else this.lose({ why: why || undefined, message: undefined });
	}

	private end(news: Partial<Status>) {
		this.forget();
		clearInterval(this.watching);
		this.say({ ...news, phase: "ended", canChange: false, unsent: this.opened && this.lacks() });
	}

	private lose(news: Partial<Status>) {
		this.forget();
		const wait = Math.min(this.times.again * 2 ** this.tries, this.times.longest);
		this.tries++;
		this.retrying = setTimeout(() => void this.connect(), wait * (0.5 + Math.random() / 2));
		this.say({ ...news, phase: "lost", unsent: this.opened && this.lacks() });
	}

	/** What was on its way over the last connection never arrived, for all this side knows. */
	private forget() {
		this.ready = false;
		for (const [, had] of [...this.sent].reverse()) {
			for (const [id, known] of had) {
				if (known) this.known.set(id, known);
				else this.known.delete(id);
			}
		}
		for (const id of this.sentImages) this.there.delete(id);
		this.sent.clear();
		this.sentImages = [];
		this.wanted.clear();
		if (this.peers.size > 0) {
			this.peers.clear();
			this.canvas.others([]);
		}
		this.followed = false;
		this.stillFollowing();
	}

	/** Tells the Drive that its last message of a type is dealt with, so that the next can come: not at once, which
	 * would be more often than anybody sees. */
	private got(of: "change" | "pointers" | "view", within: number) {
		const ws = this.ws;
		setTimeout(() => {
			if (ws && this.ws === ws) ws.send(`{"type":"got","of":"${of}"}`);
		}, within);
	}

	private hear(m: unknown) {
		if (!isObject(m)) return;
		const elements = (Array.isArray(m.elements) ? m.elements : []) as Element[];
		const settings = isObject(m.appState) ? m.appState : {};
		switch (m.type) {
			case "open": {
				const line = typeof m.line === "string" ? m.line : undefined;
				if (this.opened && line !== this.line) {
					this.over("replaced");
					return;
				}
				this.line = line;
				this.got("change", 0);
				this.ready = true;
				this.tries = 0;
				this.known = new Map(elements.map((e) => [e.id, knownOf(e)]));
				this.toPoint = { at: this.at !== null, selected: this.selected.length > 0 };
				this.there = new Set(Array.isArray(m.images) ? (m.images as string[]) : []);
				this.refused.clear();
				this.refusedImages.clear();
				if (isObject(m.limits)) this.limits = { ...this.limits, ...m.limits };
				const canChange = m.may === "change";
				this.quiet = m.may === "watch";
				if (this.opened) {
					// What was set here while there was no connection stays; the elements say themselves which is newer.
					const mine = this.settingsChanged();
					this.take(this.deletedMeanwhile().concat(elements), Object.fromEntries(Object.entries(settings).filter(([k]) => !(k in mine))));
					this.knownSettings = settings;
				} else {
					this.opened = true;
					this.knownSettings = settings;
					this.canvas.open(elements, settings);
				}
				this.say({ phase: "open", why: undefined, message: undefined, canChange, refused: undefined, name: typeof m.name === "string" ? m.name : this.status.name });
				this.want();
				this.push();
				break;
			}
			case "change": {
				this.got("change", this.times.changes);
				// What the Drive says is what it has, but for what is on its way there and it had not seen yet.
				const onTheWay = this.onTheWay();
				for (const e of elements) if (!onTheWay.has(e.id) || newer(e, this.known.get(e.id))) this.known.set(e.id, knownOf(e));
				this.knownSettings = { ...this.knownSettings, ...settings };
				this.take(elements, settings);
				this.want();
				this.touched();
				break;
			}
			case "want":
				// It asks for images of shapes that were sent without: this page thought that it had them.
				for (const id of Array.isArray(m.images) ? (m.images as string[]) : []) if (!this.sentImages.includes(id)) this.there.delete(id);
				this.touched();
				break;
			case "people":
				this.people(Number(m.you), Array.isArray(m.people) ? (m.people as Peer[]) : []);
				break;
			case "pointers":
				this.got("pointers", this.times.pointers);
				this.pointers(Array.isArray(m.pointers) ? (m.pointers as Record<string, unknown>[]) : []);
				break;
			case "followed":
				this.followed = m.yes === true;
				this.toView = this.followed && this.view !== null;
				if (this.toView) this.tellView();
				break;
			case "view": {
				this.got("view", this.times.views);
				const { x, y, width, height } = m;
				if (m.id !== this.whom?.id || !isNumber(x) || !isNumber(y) || !isNumber(width) || !isNumber(height) || !(width > 0 && height > 0)) break;
				this.canvas.show({ x, y, width, height });
				break;
			}
			case "unfollowed":
				if (this.whom && this.whom.id === m.id) this.follow(null);
				break;
			case "taken":
				this.taken(Number(m.n), Array.isArray(m.refused) ? (m.refused as { id: string; why: Reason }[]) : []);
				break;
			case "image": {
				const id = this.sentImages.shift();
				if (id !== undefined && m.why) {
					this.there.delete(id);
					// The storage of the Drive failed: worth another try. Too large or no image: not with this one.
					if (m.why !== "failed") this.refusedImages.add(id);
					this.say({ refused: String(m.why) });
				}
				this.touched();
				break;
			}
			case "save":
				if (m.state === "saved") {
					const held = [...this.onTheWay()].map((id) => [id, this.file.get(id)] as const);
					this.file = new Map(this.known);
					for (const [id, was] of held) {
						if (was) this.file.set(id, was);
						else this.file.delete(id);
					}
				}
				this.say({ save: m.state === "failed" || m.state === "waiting" ? m.state : "saved", saveWhy: typeof m.why === "string" ? m.why : undefined });
				break;
			case "may":
				this.quiet = m.may === "watch";
				this.say({ canChange: m.may === "change", unsent: this.lacks() });
				break;
			case "name":
				if (typeof m.name === "string") this.say({ name: m.name });
				break;
			case "closed": {
				const copy = typeof m.copy === "string" ? m.copy : undefined;
				const copyWhy = typeof m.copyWhy === "string" ? m.copyWhy : undefined;
				// The copy has everything that the Drive took, whether the file had it or not.
				if (copy) this.say({ copy, save: "saved" });
				else if (copyWhy) this.say({ copyWhy, save: "failed" });
				this.over(typeof m.why === "string" ? m.why : "");
				break;
			}
		}
	}

	/** The elements sent and not answered yet. */
	private onTheWay(): Set<string> {
		return new Set([...this.sent.values()].flatMap((had) => [...had.keys()]));
	}

	/** Of what is here, as deleted: what the file held, and is not in the drawing that was just opened again. */
	private deletedMeanwhile(): Element[] {
		return this.canvas.elements().flatMap((e) => {
			const held = this.file.get(e.id);
			if (e.isDeleted || this.known.has(e.id) || held?.version !== e.version || held.nonce !== e.versionNonce) return [];
			const deleted = { ...e, isDeleted: true, version: e.version + 1, versionNonce: 0 };
			this.known.set(e.id, knownOf(deleted)); // so it is not sent, not even while it is still in somebody's hand here
			return [deleted];
		});
	}

	private people(me: number, people: Peer[]) {
		const alone = this.peers.size === 0;
		const here = new Map<number, Peer>();
		const self = people.find((p) => isObject(p) && p.id === me)?.who;
		for (const p of people) {
			if (!isObject(p) || !isNumber(p.id) || !isNumber(p.who) || p.id === me) continue;
			here.set(p.id, { selected: [], ...this.peers.get(p.id), id: p.id, who: p.who, self: p.who === self, name: String(p.name ?? ""), watches: p.watches === true });
		}
		this.peers = here;
		if (alone && here.size > 0) {
			this.toPoint = { at: this.at !== null, selected: this.selected.length > 0 };
			this.tellPointer();
		}
		this.canvas.others([...here.values()]);
		this.stillFollowing();
	}

	private pointers(pointers: Record<string, unknown>[]) {
		for (const p of pointers) {
			const peer = isObject(p) ? this.peers.get(p.id as number) : undefined;
			if (!peer) continue;
			const { x, y } = p;
			this.peers.set(peer.id, {
				...peer,
				at: isNumber(x) && isNumber(y) ? { x, y, tool: p.tool === "laser" ? "laser" : "pointer", down: p.down === true } : undefined,
				selected: Array.isArray(p.selected) ? (p.selected as string[]) : peer.selected,
			});
		}
		this.canvas.others([...this.peers.values()]);
	}

	/** Puts others' elements on the canvas, and keeps those it did not take for the next time. */
	private take(elements: Element[], settings: Settings) {
		if (elements.length === 0 && Object.keys(settings).length === 0) return;
		this.canvas.merge(elements, settings);
		const here = new Map(this.canvas.elements().map((e) => [e.id, e]));
		for (const e of elements) {
			const mine = here.get(e.id);
			if (mine && newer(e, knownOf(mine))) {
				this.later.set(e.id, e);
				continue;
			}
			this.later.delete(e.id);
			// Of this person's change that the Drive refused nothing is left here.
			if (mine && !newer(mine, knownOf(e)) && this.refused.get(e.id) === "view") this.refused.delete(e.id);
		}
	}

	private taken(n: number, refused: { id: string; why: Reason }[]) {
		for (const [number, had] of this.sent) {
			if (number > n) continue;
			this.sent.delete(number);
			for (const id of had.keys()) this.refused.delete(id);
		}
		if (refused.length > 0) {
			const deleted = new Set(this.canvas.elements().filter((e) => e.isDeleted).map((e) => e.id));
			// A shape that is gone here need not go into the drawing; but one that this person deleted is still in it.
			for (const { id, why } of refused) if (why === "view" || !deleted.has(id)) this.refused.set(id, why);
		}
		this.noteRefused();
		this.push();
	}

	private noteRefused() {
		// "view" is told as what it is: unsent, by someone who may only watch.
		const why = [...this.refused.values()].find((w) => w !== "view");
		if (this.refusedImages.size > 0) {
			const used = new Set(this.canvas.elements().filter((e) => !e.isDeleted).map((e) => e.fileId));
			for (const id of this.refusedImages) if (!used.has(id)) this.refusedImages.delete(id);
		}
		this.say({ refused: why ?? (this.refusedImages.size > 0 ? "full" : undefined) });
	}

	private gotImage(image: unknown) {
		if (!isObject(image) || typeof image.id !== "string" || typeof image.dataURL !== "string") return;
		this.canvas.addImage(image as Image);
	}

	/** Asks for the images the drawing shows and this page does not have. */
	private want() {
		const images: string[] = [];
		for (const e of this.canvas.elements()) {
			const id = e.fileId;
			if (!id || e.isDeleted || this.wanted.has(id) || this.canvas.image(id)) continue;
			this.wanted.add(id);
			images.push(id);
		}
		if (images.length > 0) this.ws?.send(JSON.stringify({ type: "want", images }));
	}

	private settingsChanged(): Settings {
		return Object.fromEntries(Object.entries(this.canvas.settings()).filter(([k, v]) => v !== this.knownSettings[k] && this.opened));
	}

	/** Whether an element here is one the Drive should have and does not. A deleted one it never had is nothing to it. */
	private due(e: Element): boolean {
		const known = this.known.get(e.id);
		return newer(e, known) && !(e.isDeleted ? !known : this.canvas.unfinished(e));
	}

	private lacks(): boolean {
		if (this.sent.size > 0 || this.sentImages.length > 0 || this.refused.size > 0 || this.refusedImages.size > 0) return true;
		return this.canvas.elements().some((e) => this.due(e));
	}

	/** Sends what the Drive lacks, as far as it keeps up. */
	private push() {
		clearTimeout(this.pushing);
		this.pushing = undefined;
		if (this.later.size > 0) this.take([...this.later.values()], {});
		const ws = this.ws;
		if (!ws || !this.ready || !this.status.canChange) {
			this.say({ unsent: this.opened && this.lacks() });
			return;
		}
		let batch: string[] = [];
		let ids = new Map<string, Known | undefined>();
		let size = 0;
		let appState = this.settingsChanged();
		const send = () => {
			if (batch.length === 0 && Object.keys(appState).length === 0) return;
			this.n++;
			ws.send(`{"type":"change","n":${this.n},"elements":[${batch.join(",")}],"appState":${JSON.stringify(appState)}}`);
			this.sent.set(this.n, ids);
			this.owe();
			this.knownSettings = { ...this.knownSettings, ...appState };
			batch = [];
			ids = new Map();
			size = 0;
			appState = {};
		};
		let held = false;
		for (const e of this.canvas.elements()) {
			if (e.fileId && !e.isDeleted && !this.imageSent(ws, e.id, e.fileId)) {
				held = true;
				continue;
			}
			if (!this.due(e)) continue;
			if (this.sent.size >= AHEAD) break; // more goes when these are answered
			const text = JSON.stringify(e);
			const had = this.known.get(e.id);
			this.known.set(e.id, knownOf(e));
			// Each character is a byte or more.
			if (text.length * 3 > this.limits.message && new TextEncoder().encode(text).length > this.limits.message - 1024) {
				this.refused.set(e.id, "full");
				continue;
			}
			if (size + text.length > BATCH) send();
			batch.push(text);
			ids.set(e.id, had);
			size += text.length;
		}
		send();
		if (held && !this.pushing) this.pushing = setTimeout(() => this.push(), Math.min(1000, this.times.image / 4));
		this.noteRefused();
		this.say({ unsent: this.lacks() });
	}

	/** Sends an element's image unless the Drive has it. False: the image is not here yet, and the element waits. */
	private imageSent(ws: WebSocket, element: string, id: string): boolean {
		if (this.there.has(id) || this.refusedImages.has(id)) return true;
		const image = this.canvas.image(id);
		if (!image) {
			// One that is being read, or one of others' that comes from the Drive. Neither may hold the element for ever.
			if (this.known.has(element)) return true;
			const since = this.waiting.get(id) ?? Date.now();
			this.waiting.set(id, since);
			return Date.now() - since > this.times.image;
		}
		this.waiting.delete(id);
		if (this.sentImages.length > 0) return false; // one at a time: they are large
		// The id is first, so that the Drive knows it before the rest has come.
		const record = new TextEncoder().encode(JSON.stringify({ id, ...(image as object) }));
		if (record.length > this.limits.image) {
			this.refusedImages.add(id);
			return true;
		}
		ws.send(record);
		this.there.add(id);
		this.sentImages.push(id);
		this.owe();
		return true;
	}

	/** Something was sent that the Drive answers. */
	private owe() {
		if (this.sent.size + this.sentImages.length === 1) this.lastWord = Date.now();
	}

	/** Gives a connection up on which nothing moves any more, though an answer is due. */
	private watch() {
		const ws = this.ws;
		if (!ws) return;
		const left = ws.bufferedAmount;
		if (left !== this.left) this.lastWord = Date.now(); // it still goes out
		this.left = left;
		const due = !this.ready || this.sent.size > 0 || this.sentImages.length > 0;
		if (due && Date.now() - this.lastWord > this.times.silence) this.over("");
	}
}
