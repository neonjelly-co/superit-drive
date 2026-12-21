// The connection of an open drawing, against a Drive and a canvas made up here: what is sent, what is sent again, and
// what the person is told. The Drive's side of the same messages is tested in internal/drawings. Run with `bun test`.
import { afterEach, describe, expect, test } from "bun:test";
import { type Canvas, Connection, type Element, type Image, type Peer, type Settings, type Status, usual } from "./connection";

const times = { ...usual, together: 2, again: 5, longest: 20, silence: 100, image: 40, point: 5, pointers: 10, changes: 5 };
const soon = (ms = 15) => new Promise((resolve) => setTimeout(resolve, ms));

type Message = { type: string; of?: string; selected?: string[]; x?: number; n?: number; elements?: Element[]; images?: string[]; appState?: Settings };

/** A WebSocket whose other end is the test. */
class Socket {
	binaryType = "";
	bufferedAmount = 0;
	closed = false;
	onmessage: ((e: { data: unknown }) => void) | null = null;
	onclose: ((e: { code: number; reason: string }) => void) | null = null;
	got: Message[] = [];
	/** What it said that it has dealt with. */
	dealt: (string | undefined)[] = [];
	send(data: string | Uint8Array) {
		if (this.closed) return;
		const m: Message = typeof data === "string" ? JSON.parse(data) : { type: "bytes", images: [JSON.parse(new TextDecoder().decode(data)).id] };
		if (m.type === "got") this.dealt.push(m.of);
		else this.got.push(m);
	}
	close() {
		this.closed = true;
	}
	says(m: object) {
		this.onmessage?.({ data: JSON.stringify(m) });
	}
	drops(reason = "", code = 1006) {
		this.closed = true;
		this.onclose?.({ code, reason });
	}
	changes = () => this.got.filter((m) => m.type === "change");
	takes(refused: object[] = []) {
		this.says({ type: "taken", n: this.changes().at(-1)?.n, refused });
	}
}

const el = (id: string, version = 1, more: Partial<Element> & { big?: string } = {}): Element => ({ id, version, versionNonce: 1, ...more });

class Page implements Canvas {
	scene = new Map<string, Element>();
	set: Settings = {};
	images = new Map<string, Image>();
	busy = "";
	peers: readonly Peer[] = [];
	others(peers: readonly Peer[]) {
		this.peers = peers;
	}
	open(elements: Element[]) {
		this.merge(elements);
	}
	merge(elements: Element[]) {
		for (const e of elements) {
			const mine = this.scene.get(e.id);
			if (e.id !== this.busy && (!mine || e.version >= mine.version)) this.scene.set(e.id, e);
		}
	}
	elements = () => [...this.scene.values()];
	settings = () => this.set;
	unfinished = (e: Element) => e.id === "dot";
	image = (id: string) => this.images.get(id);
	addImage(i: Image) {
		this.images.set(i.id, i);
	}
	draw(...elements: Element[]) {
		for (const e of elements) this.scene.set(e.id, e);
	}
}

let connection: Connection | undefined;
afterEach(() => connection?.dispose());

async function open(message: object = {}, refuses?: () => { status: number; message: string } | undefined) {
	const sockets: Socket[] = [];
	const page = new Page();
	const told: Status[] = [];
	const c = new Connection(
		{
			ask: async () => {
				const no = refuses?.();
				if (no) throw no;
				return { name: "Plan.excalidraw", canWrite: true };
			},
			connect: () => {
				sockets.push(new Socket());
				return sockets.at(-1) as unknown as WebSocket;
			},
		},
		page,
		(s) => told.push(s),
		times,
	);
	connection = c;
	await soon(1);
	sockets[0]?.says({ type: "open", may: "change", name: "Plan.excalidraw", elements: [], images: [], appState: {}, ...message });
	return { c, page, sockets, told, drawn: (...e: Element[]) => (page.draw(...e), c.touched()), last: () => sockets.at(-1) as Socket };
}

describe("an open drawing", () => {
	test("is not changed by opening it", async () => {
		const { c, sockets } = await open({ elements: [el("a", 3)] });
		c.touched();
		await soon();
		expect(sockets[0]?.got).toEqual([]);
		expect(c.status).toMatchObject({ phase: "open", canChange: true, unsent: false });
	});

	test("sends what is newer here, once, and nothing unfinished", async () => {
		const { c, page, last, drawn } = await open({ elements: [el("a", 3), el("b", 1)] });
		drawn(el("a", 4), el("c"), el("dot"), el("gone", 2, { isDeleted: true }), el("b", 2, { isDeleted: true }));
		expect(c.wouldLose()).toBe(true);
		page.set = { viewBackgroundColor: "#fff" };
		await soon();
		expect(last().changes().map((m) => [m.elements?.map((e) => e.id), m.appState])).toEqual([[["a", "b", "c"], { viewBackgroundColor: "#fff" }]]);
		expect(c.wouldLose()).toBe(true); // it has not said that it has them
		last().takes();
		await soon();
		expect(last().got.length).toBe(1);
		expect(c.wouldLose()).toBe(false);
		expect(c.status.unsent).toBe(false);
	});

	test("does not send back what others drew, and takes it later when the element was in use", async () => {
		const { page, last, c } = await open({ elements: [el("a")] });
		page.busy = "a";
		last().says({ type: "change", elements: [el("a", 5), el("b", 2)] });
		await soon();
		expect(page.scene.get("a")?.version).toBe(1);
		page.busy = "";
		c.touched();
		await soon();
		expect(page.scene.get("a")?.version).toBe(5);
		expect(last().changes()).toEqual([]);
	});

	test("sends a large drawing in parts, and waits when the Drive does not keep up", async () => {
		const { last, drawn } = await open();
		drawn(...Array.from({ length: 40 }, (_, i) => el(`e${i}`, 1, { big: "x".repeat(60_000) })));
		await soon();
		expect(last().changes().length).toBeLessThanOrEqual(5);
		for (let i = 0; i < 20; i++) {
			last().takes();
			await soon(1);
		}
		const ids = last().changes().flatMap((m) => m.elements?.map((e) => e.id) ?? []);
		expect(ids.length).toBe(40);
		expect(new Set(ids).size).toBe(40);
	});

	test("sends an image before its element, and asks for those it lacks", async () => {
		const { page, last, drawn, c } = await open({ elements: [el("far", 1, { fileId: "f" })], images: ["f"] });
		expect(last().got).toEqual([{ type: "want", images: ["f"] }]);
		drawn(el("p", 1, { fileId: "g" }));
		await soon();
		expect(last().changes()).toEqual([]); // still being read
		page.images.set("g", { id: "g", dataURL: "data:image/png;base64,AAAA" });
		c.touched();
		await soon();
		expect(last().got.slice(1).map((m) => m.type)).toEqual(["bytes", "change"]);
	});

	test("tells what the Drive does not take, until it is gone", async () => {
		const { c, last, drawn } = await open();
		drawn(el("a"));
		await soon();
		last().takes([{ id: "a", why: "full" }]);
		expect(c.status.refused).toBe("full");
		expect(c.wouldLose()).toBe(true);
		drawn(el("a", 2, { isDeleted: true }));
		await soon();
		last().takes();
		await soon();
		expect(c.status.refused).toBeUndefined();
		expect(c.wouldLose()).toBe(false);
	});

	test("warns when a save failed", async () => {
		const { c, last } = await open();
		last().says({ type: "save", state: "failed", why: "full" });
		expect(c.status).toMatchObject({ save: "failed", saveWhy: "full" });
		expect(c.wouldLose()).toBe(true);
		last().says({ type: "save", state: "saved" });
		expect(c.wouldLose()).toBe(false);
	});

	test("sends nothing for a viewer, and says when what was drawn is lost", async () => {
		const { c, last, drawn } = await open();
		last().says({ type: "may", may: "view" });
		drawn(el("a"));
		await soon();
		expect(last().got).toEqual([]);
		expect(c.status).toMatchObject({ canChange: false, unsent: true });
	});
});

describe("someone who may only watch from one moment to the next", () => {
	test("is told that what was on its way is not in the drawing, a deletion and a setting too", async () => {
		for (const [change, refused] of [
			[el("a", 4), "a"],
			[el("a", 4, { isDeleted: true }), "a"],
			[el("new"), "new"],
			[undefined, ""],
		] as const) {
			const { c, page, last, drawn } = await open({ elements: [el("a", 3)] });
			if (!change) page.set = { viewBackgroundColor: "#000" };
			drawn(...(change ? [change] : []));
			await soon();
			last().says({ type: "may", may: "view" });
			last().takes([{ id: refused, why: "view" }]);
			expect(c.status).toMatchObject({ canChange: false, unsent: true, refused: undefined });
			expect(c.wouldLose()).toBe(true);
			await soon();
			expect(last().changes().length).toBe(1);
			c.dispose();
		}
	});

	test("is told nothing when the Drive had taken it", async () => {
		const { c, last, drawn } = await open();
		drawn(el("a"));
		await soon();
		last().takes();
		last().says({ type: "may", may: "view" });
		expect(c.status).toMatchObject({ canChange: false, unsent: false });
	});

	test("is not told of it any more when somebody else has changed the same since", async () => {
		const { c, last, drawn } = await open({ elements: [el("a", 3)] });
		drawn(el("a", 4));
		await soon();
		last().says({ type: "may", may: "view" });
		last().takes([{ id: "a", why: "view" }]);
		last().says({ type: "change", elements: [el("a", 5)] });
		await soon();
		expect(c.status.unsent).toBe(false);
	});

	test("is told when all access went with it", async () => {
		const { c, last, drawn } = await open({ elements: [el("a", 3)] });
		drawn(el("a", 4, { isDeleted: true }));
		await soon();
		last().says({ type: "closed", why: "no-access" });
		expect(c.status).toMatchObject({ phase: "ended", unsent: true });
	});
});

describe("a connection that is lost", () => {
	test("is made again, and what the Drive lacks is sent then: also what it never confirmed", async () => {
		const { c, page, sockets, last, drawn } = await open();
		drawn(el("a"));
		await soon();
		last().drops();
		expect(c.status).toMatchObject({ phase: "lost", unsent: true, canChange: true });
		drawn(el("b"));
		await soon(40);
		expect(sockets.length).toBe(2);
		last().says({ type: "open", may: "change", elements: [el("theirs")], images: [], appState: {} });
		await soon();
		expect(page.scene.has("theirs")).toBe(true);
		expect(last().changes().flatMap((m) => m.elements?.map((e) => e.id))).toEqual(["a", "b"]);
		last().takes();
		expect(c.status).toMatchObject({ phase: "open", unsent: false });
	});

	test("is one on which nothing moves any more", async () => {
		const { c, last, drawn, sockets } = await open();
		await soon(200);
		expect(c.status.phase).toBe("open"); // silence is no loss while nothing is due
		drawn(el("a"));
		await soon(250);
		expect(sockets.length).toBeGreaterThan(1);
		expect(last().closed).toBe(false);
	});

	test("comes back by itself within a second, everybody's at a moment of its own", async () => {
		expect(usual.again).toBeLessThanOrEqual(1000);
		const began: number[] = [];
		const all = Array.from({ length: 20 }, () => {
			const sockets: Socket[] = [];
			const c = new Connection(
				{
					ask: async () => ({ name: "", canWrite: true }),
					connect: () => {
						sockets.push(new Socket());
						if (sockets.length === 2) began.push(Date.now());
						return sockets.at(-1) as unknown as WebSocket;
					},
				},
				new Page(),
				() => {},
				{ ...usual, again: 200 },
			);
			return { c, sockets };
		});
		await soon(5);
		const cut = Date.now();
		for (const { sockets } of all) sockets[0]?.drops();
		await soon(260);
		for (const { c } of all) c.dispose();
		const waits = began.map((at) => at - cut);
		expect(waits.length).toBe(20);
		expect(Math.min(...waits)).toBeGreaterThanOrEqual(95);
		expect(Math.max(...waits) - Math.min(...waits)).toBeGreaterThan(30);
	});

	test("is not tried again when the Drive ended it for good", async () => {
		for (const [reason, phase] of [["restarting", "lost"], ["busy", "lost"], ["no-access", "ended"], ["replaced", "ended"], ["damaged", "ended"]] as const) {
			const { c, last } = await open();
			last().says({ type: "closed", why: reason });
			expect([reason, c.status.phase, c.status.why]).toEqual([reason, phase, reason]);
			c.dispose();
		}
		const { c } = await open({}, () => ({ status: 404, message: "Not here." }));
		expect(c.status).toMatchObject({ phase: "ended", message: "Not here." });
	});
});

describe("a shape that is here and not in the Drive any more", () => {
	/** Opens a drawing the file of which has a, b and c, changes some, and comes back to one that has only what is given. */
	const comeBack = async (change: (o: Awaited<ReturnType<typeof open>>) => Promise<void> | void, back: Element[], saved = true) => {
		const o = await open({ elements: [el("a", 3), el("b", 5), el("c", 1)] });
		if (saved) o.last().says({ type: "save", state: "saved" });
		await change(o);
		o.last().drops();
		await soon(40);
		o.last().says({ type: "open", may: "change", elements: back, images: [], appState: {} });
		await soon();
		const live = o.page.elements().filter((e) => !e.isDeleted).map((e) => e.id);
		return { ...o, live, sent: o.last().changes().flatMap((m) => m.elements?.map((e) => e.id)) };
	};

	test("was deleted meanwhile when the file had it so", async () => {
		const { live, sent, c } = await comeBack(() => {}, [el("b", 5)]);
		expect(live).toEqual(["b"]);
		expect(sent).toEqual([]);
		expect(c.status.unsent).toBe(false);
	});

	test("and comes back when that is undone here", async () => {
		const { last, drawn } = await comeBack(() => {}, []);
		drawn(el("a", 5));
		await soon();
		expect(last().changes().flatMap((m) => m.elements?.map((e) => e.id))).toEqual(["a"]);
	});

	test("goes back when it was changed here since: it is work somebody would lose", async () => {
		const { live, sent } = await comeBack((o) => o.drawn(el("a", 4)), []);
		expect(live).toEqual(["a"]);
		expect(sent).toEqual(["a"]);
	});

	test("goes back when the Drive had it, and was killed before the file did", async () => {
		const { live, sent } = await comeBack(async (o) => {
			o.last().says({ type: "save", state: "waiting" });
			o.last().says({ type: "change", elements: [el("theirs", 2)] });
			o.drawn(el("mine", 1));
			await soon();
			o.last().takes();
		}, [el("a", 3), el("b", 5), el("c", 1)]);
		expect(live).toEqual(["a", "b", "c", "theirs", "mine"]);
		expect(sent).toEqual(["theirs", "mine"]);
	});

	test("goes back when it was still on its way as the file was saved", async () => {
		const { sent } = await comeBack(async (o) => {
			o.drawn(el("a", 4), el("mine", 1));
			await soon();
			o.last().says({ type: "save", state: "saved" });
		}, [el("b", 5)]);
		expect(sent).toEqual(["a", "mine"]);
	});

	test("goes back when nothing is known of the file", async () => {
		const { sent } = await comeBack(() => {}, [], false);
		expect(sent).toEqual(["a", "b", "c"]);
	});
});

describe("others in the drawing", () => {
	const people = (...ids: [number, number, string][]) => ({ type: "people", you: 1, people: ids.map(([id, who, name]) => ({ id, who, name })) });

	test("are shown with where they point, and gone when they or the connection are", async () => {
		const { page, last } = await open();
		last().says(people([1, 1, "Réka"], [2, 1, "Réka"], [3, 2, "Bence"]));
		expect(page.peers.map((p) => [p.name, p.self])).toEqual([["Réka", true], ["Bence", false]]);
		last().says({ type: "pointers", pointers: [{ id: 3, x: 1, y: 2, tool: "laser", down: true, selected: ["a"] }, { id: 9, x: 1, y: 1 }] });
		expect(page.peers[1]).toMatchObject({ at: { x: 1, y: 2, tool: "laser", down: true }, selected: ["a"] });
		last().says({ type: "pointers", pointers: [{ id: 3 }] });
		expect(page.peers[1]).toMatchObject({ at: undefined, selected: ["a"] });
		last().says(people([1, 1, "Réka"], [3, 2, "Bence"]));
		expect(page.peers[0]).toMatchObject({ id: 3, selected: ["a"] });
		last().drops();
		expect(page.peers).toEqual([]);
	});

	test("are told where this person points: not too often, the last of it, and not when there is nobody", async () => {
		const { c, last } = await open();
		c.point({ x: 1, y: 1, tool: "pointer", down: false });
		c.select(["a"]);
		await soon();
		expect(last().got).toEqual([]);
		last().says(people([1, 1, "Réka"], [3, 2, "Bence"]));
		await soon();
		expect(last().got).toEqual([{ type: "pointer", x: 1, y: 1, tool: "pointer", down: false, selected: ["a"] } as never]);
		for (let x = 0; x < 50; x++) c.point({ x, y: 1, tool: "pointer", down: false });
		c.select(["a"]);
		await soon();
		expect(last().got.length).toBeLessThanOrEqual(3);
		expect(last().got.at(-1)).toEqual({ type: "pointer", x: 49, y: 1, tool: "pointer", down: false } as never);
		last().bufferedAmount = 1e6; // a line that does not keep up
		c.point(null);
		await soon(30);
		expect(last().got.at(-1)?.x).toBe(49);
		last().bufferedAmount = 0;
		await soon(30);
		expect(last().got.at(-1)).toEqual({ type: "pointer" });
		c.select(Array.from({ length: 1000 }, (_, i) => `e${i}`));
		await soon();
		expect(last().got.at(-1)?.selected).toEqual([]);
		expect(c.status.unsent).toBe(false);
	});

	test("are told of by the Drive only as fast as this page takes it in", async () => {
		const { last } = await open();
		await soon(5);
		expect(last().dealt).toEqual(["change"]);
		last().says({ type: "change", elements: [el("a")] });
		last().says({ type: "pointers", pointers: [] });
		expect(last().dealt.length).toBe(1);
		await soon(30);
		expect(last().dealt).toEqual(["change", "change", "pointers"]);
	});
});

test("an image the Drive lacks after all is sent when it asks", async () => {
	const { page, last, drawn } = await open({ elements: [], images: ["f"] });
	page.images.set("f", { id: "f", dataURL: "data:image/png;base64,AAAA" });
	drawn(el("p", 1, { fileId: "f" }));
	await soon();
	expect(last().got.map((m) => m.type)).toEqual(["change"]);
	last().says({ type: "want", images: ["f"] });
	last().takes();
	await soon();
	expect(last().got.map((m) => m.type)).toEqual(["change", "bytes"]);
});

test("what the Drive has older than here goes there again", async () => {
	const { last, drawn } = await open({ elements: [el("a", 1)] });
	drawn(el("a", 4, { isDeleted: true }));
	await soon();
	last().takes();
	// The Drive had forgotten that it was deleted, and got an older copy from somebody.
	last().says({ type: "change", elements: [el("a", 2)] });
	await soon();
	expect(last().changes().flatMap((m) => m.elements?.map((e) => e.version))).toEqual([4, 4]);
});

test("leaving sends what was drawn in the last moment", async () => {
	const { c, last, drawn } = await open();
	drawn(el("a"));
	c.dispose();
	expect(last().changes().length).toBe(1);
	expect(last().closed).toBe(true);
});

describe("a drawing that something else replaced", () => {
	const mine = { line: "one", elements: [el("a", 3), el("b", 2)] };
	const theirs = { type: "open", may: "change", name: "Plan.excalidraw", line: "two", elements: [el("a", 1), el("z")], images: [], appState: {} };

	test("is over, and nothing of it goes into the one that is there now", async () => {
		const { c, page, last, sockets, drawn } = await open(mine);
		last().says({ type: "save", state: "saved" });
		last().drops();
		drawn(el("a", 4), el("c"));
		await soon(20);
		expect(sockets.length).toBe(2);
		last().says(theirs);
		await soon(30);
		expect(last().got).toEqual([]);
		expect(sockets.length).toBe(2); // it is not tried again
		expect(c.status).toMatchObject({ phase: "ended", why: "replaced", canChange: false, unsent: true });
		expect(c.wouldLose()).toBe(true);
		// And what the new one does not have was not deleted here: it can be downloaded as it was.
		expect(page.elements().map((e) => [e.id, e.version, e.isDeleted ?? false])).toEqual([["a", 4, false], ["b", 2, false], ["c", 1, false]]);
	});

	test("goes on when only rooms have written it", async () => {
		const { c, last, drawn } = await open(mine);
		last().drops();
		drawn(el("c"));
		await soon(20);
		last().says({ ...theirs, line: "one", elements: mine.elements });
		await soon();
		expect(c.status.phase).toBe("open");
		expect(last().changes().map((m) => m.elements?.map((e) => e.id))).toEqual([["c"]]);
	});

	test("tells what its copy is called, and what is not in it", async () => {
		const { c, last, drawn } = await open(mine);
		drawn(el("a", 4));
		await soon();
		last().takes();
		last().says({ type: "save", state: "waiting" });
		last().says({ type: "closed", why: "replaced", copy: "Plan (conflict).excalidraw" });
		expect(c.status).toMatchObject({ phase: "ended", copy: "Plan (conflict).excalidraw", save: "saved", unsent: false });
		expect(c.wouldLose()).toBe(false);
		connection?.dispose();

		const again = await open(mine);
		again.drawn(el("a", 4));
		await soon();
		again.last().says({ type: "closed", why: "replaced", copy: "Plan (conflict).excalidraw" });
		expect(again.c.status.unsent).toBe(true);
		expect(again.c.wouldLose()).toBe(true);
	});

	test("tells that there is no copy", async () => {
		const { c, last } = await open(mine);
		last().says({ type: "closed", why: "replaced", copyWhy: "full" });
		expect(c.status).toMatchObject({ phase: "ended", copyWhy: "full" });
		expect(c.wouldLose()).toBe(true);
	});

	test("before it was shown, is opened once more", async () => {
		const { c, sockets } = await open({ type: "closed", why: "replaced" });
		await soon(20);
		expect(sockets.length).toBe(2);
		sockets[1]?.says(theirs);
		expect(c.status.phase).toBe("open");
	});

	test("only renamed, goes on under its name", async () => {
		const { c, last } = await open(mine);
		last().says({ type: "name", name: "Plan 2.excalidraw" });
		expect(c.status).toMatchObject({ phase: "open", name: "Plan 2.excalidraw" });
	});
});
