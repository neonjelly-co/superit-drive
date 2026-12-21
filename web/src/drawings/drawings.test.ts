// What the Drive changes of Excalidraw, around the drawing itself. Run with `bun test`.
import { describe, expect, test } from "bun:test";
import { readdirSync } from "node:fs";
import { complete, missing } from "../i18n/excalidraw-hu";
import { onlyImage, withoutTexts } from "./scene-files";

const locales = `${import.meta.dir}/../../node_modules/@excalidraw/excalidraw/dist/dev/locales`;
const words = async (code: string) => {
	const file = readdirSync(locales).find((f) => f.startsWith(`${code}-`) && f.endsWith(".js"));
	const { default: _, ...groups } = await import(`${locales}/${file}`);
	return groups;
};
type Words = { [key: string]: string | Words };
const flat = (w: Words, at = ""): [string, string][] => Object.entries(w).flatMap(([k, v]) => (typeof v === "string" ? [[at + k, v] as [string, string]] : flat(v, `${at}${k}.`)));

/** Texts of what a drawing's page does not have: they stay in English, and nobody sees them. */
const NOT_HERE =
	/^(library|roomDialog|shareDialog|publishDialog|publishSuccessDialog|welcomeScreen|overwriteConfirm|mermaid|userList|commandPalette\.(?!title)|errorSplash)|magicframe|mermaid|textToDiagram|labels\.(convertToCode|loadScene|statusPublished|prompt|followUs|discordChat|installPWA)|embeddable|unableToEmbed|unrecognizedLinkFormat|buttons\.embed|collab|CollabServer|[lL]ibrary/;

describe("Excalidraw's words", () => {
	test("are all in Hungarian, each with the pieces the English has", async () => {
		const english = new Map(flat(await words("en")));
		const hungarian = new Map(flat(complete(await words("hu-HU"))));
		const problems: string[] = [];
		for (const [key, text] of english) {
			const h = hungarian.get(key);
			if (!h && !NOT_HERE.test(key)) problems.push(`${key}: "${text}" has no Hungarian`);
		}
		const pieces = (s = "") => (s.match(/\{\{\w+\}\}|<\/?\w+>/g) ?? []).sort().join();
		for (const [key, h] of flat(missing)) {
			if (!english.has(key)) problems.push(`${key}: Excalidraw has no such text`);
			else if (pieces(h) !== pieces(english.get(key))) problems.push(`${key}: the pieces differ: "${english.get(key)}" / "${h}"`);
		}
		expect(problems).toEqual([]);
	});
});

describe("a dropped file", () => {
	const chunk = (name: string, body: string) => {
		const size = new Uint8Array(4);
		new DataView(size.buffer).setUint32(0, body.length);
		return [...size, ...new TextEncoder().encode(name + body), 1, 2, 3, 4];
	};
	const png = (...chunks: number[][]) => new Uint8Array([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a, ...chunks.flat()]);

	test("that is a PNG with a drawing in it is only the image", () => {
		const [head, text, end] = [chunk("IHDR", "x"), chunk("tEXt", "application/vnd.excalidraw+json\0{}"), chunk("IEND", "")];
		expect(withoutTexts(png(head, text, end))).toEqual(png(head, end));
		for (const other of [png(head, end), png(head, end.slice(0, 5)), new Uint8Array([1, 2, 3])]) expect(withoutTexts(other)).toEqual(other);
	});

	test("that is an SVG with a drawing in it is only the image, and anything else is nothing", async () => {
		const svg = await onlyImage(new File(["<svg><!-- payload-type:application/vnd.excalidraw+json --></svg>"], "a.svg", { type: "image/svg+xml" }));
		expect(await svg?.text()).not.toContain("vnd.excalidraw");
		expect(await onlyImage(new File(["{}"], "a.excalidraw", { type: "" }))).toBeNull();
		expect(await onlyImage(new File(["{}"], "a.json", { type: "application/json" }))).toBeNull();
	});
});
