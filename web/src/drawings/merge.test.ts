// How others' changes come into the drawing on the page: Excalidraw's own rule, the same as the Drive's, and shapes with
// the same place in the order. Run with `bun test`.
import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import shared from "../../../internal/drawings/testdata/merge.json";
import type { Element } from "./connection";
import { ready } from "./merge";
import { idOf } from "./people";

type Placed = Element & { index?: string; x?: number };
const el = ([id, index, version, versionNonce, isDeleted, x]: (string | number | boolean)[]) =>
	({ id, type: "rectangle", index, version, versionNonce, isDeleted, x }) as Placed;

// Excalidraw itself, which looks for a browser as it is loaded, and finds as much of one as it needs for that.
let reconcile: (here: Placed[], coming: Placed[], state: object) => Placed[];
const before = { window: globalThis.window, document: globalThis.document, location: globalThis.location, Element: globalThis.Element, HTMLElement: globalThis.HTMLElement, devicePixelRatio: globalThis.devicePixelRatio };
beforeAll(async () => {
	const element = () => ({ getContext: () => ({}), style: {} });
	Object.assign(globalThis, {
		window: globalThis,
		location: new URL("http://drive.test/"),
		Element: class {},
		HTMLElement: class {},
		devicePixelRatio: 1,
		document: { createElement: element, addEventListener() {}, body: {}, documentElement: {} },
	});
	const { reconcileElements } = await import(`${import.meta.dir}/../../node_modules/@excalidraw/excalidraw/dist/dev/index.js`);
	reconcile = reconcileElements;
});
afterAll(() => {
	Object.assign(globalThis, before);
});

const nobody = new Set<string>();
const merged = (here: Placed[], coming: Placed[], busy = nobody) => reconcile(here, ready(here, coming, busy), {});

describe("copies of the same drawing", () => {
	for (const c of shared.cases) {
		test(`${c.name}, in Excalidraw as in the Drive`, () => {
			expect(reconcile(c.here.map(el), c.comes.map(el), {})).toEqual(c.stays.map(el));
			expect(merged(c.here.map(el), c.comes.map(el))).toEqual(c.stays.map(el));
		});
	}

	test("but not of what is in somebody's hand", () => {
		const [a, b] = [el(["a", "a0", 1, 1, false, 1]), el(["b", "a1", 1, 1, false, 1])];
		const stays = merged([a, b], [el(["a", "a0", 2, 1, false, 2]), el(["b", "a1", 2, 1, false, 2])], new Set(["a"]));
		expect(stays.map((e) => e.x)).toEqual([1, 2]);
		expect(stays[0]).toBe(a);
	});
});

describe("shapes with the same place in the order", () => {
	test("make way for the Drive's, and are not changed by it", () => {
		const [a, own, next, z] = [el(["a", "a0", 1, 1, false, 1]), el(["own", "a1", 4, 7, false, 1]), el(["next", "a1V", 4, 7, false, 1]), el(["z", "a2", 1, 1, false, 1])];
		const stays = merged([a, own, next, z], [el(["theirs", "a1", 9, 9, false, 2])]);
		expect(stays.map((e) => [e.id, e.index])).toEqual([["a", "a0"], ["theirs", "a1"], ["own", "a1G"], ["next", "a1V"], ["z", "a2"]]);
		expect(own).toMatchObject({ version: 4, versionNonce: 7, index: "a1G" }); // the same object: it may be in use
		expect(merged([a, own, next, z], [el(["last", "a2", 1, 1, false, 2])]).map((e) => e.id).slice(-2)).toEqual(["last", "z"]);
		expect(z.index).toBe("a3");
	});

	test("are none, when the one here moves in the same message", () => {
		const here = [el(["a", "a0", 1, 1, false, 1])];
		expect(merged(here, [el(["b", "a0", 1, 1, false, 1]), el(["a", "a5", 2, 1, false, 1])]).map((e) => [e.id, e.version])).toEqual([["b", 1], ["a", 2]]);
	});
});

test("people have colours of their own", () => {
	const hues = Array.from({ length: 37 }, (_, hue) => idOf(hue));
	expect(new Set(hues).size).toBe(37);
	hues.forEach((id, hue) => expect([id.length, id.charCodeAt(0) % 37]).toEqual([1, hue]));
});
