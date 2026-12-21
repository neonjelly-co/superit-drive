// The list of editors: a test editor added to it is in the New buttons, on files' names and in their details, and on the
// guests' page, for members and guests each with their own addresses. (The page of a public link is the Drive's own:
// internal/server/editors_test.go.) Run with `bun test` (make test runs it).
import { afterAll, beforeAll, beforeEach, describe, expect, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { FileText } from "lucide-react";
import { type ComponentType, createElement } from "react";
import { renderToStaticMarkup } from "react-dom/server";
import type { GuestAction, GuestItem, Item } from "./api";
import type { Editor } from "./editors";

const page = globalThis as unknown as Record<string, unknown>;
const before = { window: page.window, document: page.document };
const location = { pathname: "/", search: "", hash: "", assign: (to: string) => void went.push(to) };
const went: string[] = [];

const made: [number, number | null][] = [];
const sketches: Editor = {
	name: "sketches",
	page: "sketch",
	newFiles: [
		{
			name: "sketch",
			label: () => "A new sketch",
			icon: FileText,
			make: async (placeId, folderId) => {
				made.push([placeId, folderId]);
				return 77;
			},
		},
	],
	Page: ({ placeId, itemId }) => `The sketch ${itemId} in ${placeId}`,
};

// Loaded once the page they run in is there.
let editors: typeof import("./editors");
let api: typeof import("./api");
let guestApp: typeof import("./guest-app");
let fileLink: typeof import("./components/file-link");
let phoneRow: typeof import("./components/phone-row");
let details: typeof import("./components/details-panel");
let sidebar: typeof import("./components/sidebar");

beforeAll(async () => {
	page.window = {
		location,
		history: { replaceState: () => {} },
		matchMedia: () => ({ matches: false, addEventListener: () => {}, removeEventListener: () => {} }),
		localStorage: { getItem: () => "en" },
	};
	page.document = { documentElement: {}, createElement: () => ({}) };
	await (await import("./i18n")).start();
	editors = await import("./editors");
	api = await import("./api");
	guestApp = await import("./guest-app");
	fileLink = await import("./components/file-link");
	phoneRow = await import("./components/phone-row");
	details = await import("./components/details-panel");
	sidebar = await import("./components/sidebar");
	editors.editors.push(sketches);
});

afterAll(() => {
	editors.editors.pop();
	page.window = before.window;
	page.document = before.document;
});

const both = [
	{ name: "office", extensions: ["docx", "xlsx", "pptx"] },
	{ name: "sketches", extensions: ["sketch"] },
];
beforeEach(() => {
	editors.setAvailable(both);
	Object.assign(location, { pathname: "/", search: "" });
});

function show<P extends object>(component: ComponentType<P>, props: P, answers: [unknown[], unknown][] = []) {
	const client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } } });
	for (const [key, data] of answers) client.setQueryData(key, data);
	const html = renderToStaticMarkup(createElement(QueryClientProvider, { client }, createElement(component, props)));
	client.clear();
	return html.replaceAll("&amp;", "&");
}

const file = (name: string): Item => ({ id: 5, name, kind: "file", size: 3, changed: "2026-12-21T10:00:00Z" }) as Item;

describe("for a member, an editor in the list", () => {
	const bar = (onNewFile?: () => void) =>
		show(sidebar.Sidebar, {
			where: { view: "files", place: null, folder: null },
			go: () => {},
			sharedFolders: [],
			onNewFile,
			onNewSharedFolder: () => {},
			open: false,
			onClose: () => {},
		} as never);

	test("is in New, after Superit Office's three", () => {
		expect(bar(() => {})).toMatch(/Document.*Spreadsheet.*Presentation.*A new sketch/);
		expect(bar()).not.toMatch(/Document|A new sketch/); // nowhere to put one
	});

	test("stays when Superit Office is not available", () => {
		editors.setAvailable(both.slice(1));
		expect(bar(() => {})).toContain("A new sketch");
		expect(bar(() => {})).not.toMatch(/Document|Spreadsheet|Presentation/);
		expect(show(fileLink.FileLink, { placeId: 1, item: file("Offer.docx") })).toContain("/download");
		expect(show(fileLink.FileLink, { placeId: 1, item: file("Plan.sketch") })).toContain('href="/sketch?place=1&item=5"');
	});

	test("opens its files from their names, on a phone too, and their details", () => {
		const phone = (name: string) =>
			show(phoneRow.PhoneRow, { item: file(name), line: "", open: { file: file(name), placeId: 1 }, onDetails: () => {}, detailsLabel: "" } as never);
		const panel = (name: string, can: string[]) =>
			show(details.DetailsPanel, { placeId: 1, item: file(name), can, path: [], onClose: () => {}, onOpen: () => {} } as never);
		for (const [name, href] of [["Plan.SKETCH", "/sketch?place=1&item=5"], ["Offer.docx", "/edit?place=1&item=5"]] as const) {
			expect(show(fileLink.FileLink, { placeId: 1, item: file(name) })).toContain(`href="${href}"`);
			expect(phone(name)).toContain(`href="${href}"`);
			expect(panel(name, ["download", "edit"])).toMatch(new RegExp(`href="${href.replace("?", "\\?")}".*Edit in the browser`));
			expect(panel(name, ["download"])).toContain("Open in the browser");
		}
		for (const name of ["Photo.jpg", ".sketch", "sketch"]) {
			expect(show(fileLink.FileLink, { placeId: 1, item: file(name) })).toContain("/download");
		}
	});

	test("has its page at its address, and opens a new file there", async () => {
		expect(editors.editorAddress()).toBeNull();
		Object.assign(location, { pathname: "/sketch", search: "?place=1&item=5" });
		expect(editors.editorAddress()).toEqual({ editor: sketches, placeId: 1, itemId: 5 });
		Object.assign(location, { pathname: "/edit" });
		expect(editors.editorAddress()?.editor.name).toBe("office");
		for (const search of ["", "?place=1", "?place=1&item=x", "?place=0&item=5"]) {
			Object.assign(location, { search });
			expect(editors.editorAddress()).toBeNull();
		}
		await editors.startNew({ editor: sketches, file: sketches.newFiles[0] as Editor["newFiles"][number] }, 3, null);
		expect(made).toEqual([[3, null]]);
		expect(went).toEqual(["/sketch?place=3&item=77"]);
	});
});

// Last: from forGuests on, the page is the guests'.
describe("for a guest, an editor in the list", () => {
	beforeAll(() => api.forGuests());

	const me: [unknown[], unknown] = [["guest-me"], { address: "anna@client.example", project: "Kovács" }];
	const given = (name: string, can: GuestAction[], kind = "file") => ({ ...file(name), kind, can }) as GuestItem;
	const editor: GuestAction[] = ["list-as-guest", "download-as-guest", "edit-as-guest", "upload-as-guest"];
	const viewer: GuestAction[] = ["list-as-guest", "download-as-guest"];
	const at = (answers: [unknown[], unknown][]) => show(guestApp.GuestApp, {}, [me, ...answers]);
	const folder = (can: GuestAction[]) => {
		location.search = "?place=1&item=4";
		return at([
			[["guest-item", 1, 4], { item: { ...given("Clients", can, "folder"), id: 4 }, path: [] }],
			[["items", 1, 4], { items: [given("Plan.sketch", can), { ...given("Photo.jpg", can), id: 6 }], path: [], role: "editor", can }],
		]);
	};

	test("opens a file shared with them, and says whether they may change it", () => {
		const shared = (can: GuestAction[]) =>
			at([[["guest-shared"], { items: [{ ...given("Plan.sketch", can), place: 1, role: "editor", sharedBy: "Réka", shared: "" }] }]]);
		expect(shared(editor)).toMatch(/href="\/s\/guest\/sketch\?place=1&item=5"[^>]*>Edit in the browser/);
		expect(shared(viewer)).toMatch(/href="\/s\/guest\/sketch\?place=1&item=5"[^>]*>Open in the browser/);
	});

	test("opens a file from its own page, and from its folder's", () => {
		location.search = "?place=1&item=5";
		expect(at([[["guest-item", 1, 5], { item: given("Plan.sketch", viewer), path: [] }]])).toMatch(/href="\/s\/guest\/sketch\?place=1&item=5".*Open in the browser/);
		expect(folder(viewer)).toMatch(/href="\/s\/guest\/sketch\?place=1&item=5"[^>]*>Plan\.sketch/);
	});

	test("makes a new file where they may upload", () => {
		expect(folder(editor)).toContain("A new sketch");
		expect(folder(viewer)).not.toContain("A new sketch");
	});

	test("is not there when the Drive has no editor for guests: the page is as it was", () => {
		editors.setAvailable([]);
		const html = folder(editor);
		expect(html).not.toMatch(/A new sketch|Document|in the browser|\/sketch/);
		expect(html).toContain("/s/guest/api/places/1/items/5/download");
	});

	test("Superit Office's new files start from a blank one the guest can reach, and go in as an upload of theirs", async () => {
		const asked: string[] = [];
		const { fetch } = globalThis;
		const upload = api.api.upload;
		globalThis.fetch = (async (at: string) => (asked.push(at), new Response("blank"))) as unknown as typeof fetch;
		const sent: unknown[] = [];
		api.api.upload = (async (...a: unknown[]) => (sent.push(a[0], a[1], a[3], a[4]), { id: 9 })) as unknown as typeof upload;
		try {
			const office = editors.editors[0] as Editor;
			await editors.startNew({ editor: office, file: office.newFiles[0] as Editor["newFiles"][number] }, 3, 4);
		} finally {
			globalThis.fetch = fetch;
			api.api.upload = upload;
		}
		expect(asked).toEqual(["/s/guest/templates/blank.docx"]);
		expect(sent).toEqual([3, 4, "Untitled document.docx", "keep-both"]);
		expect(went.at(-1)).toBe("/s/guest/edit?place=3&item=9");
	});

	test("closing the editor leads to the page the person came from, and never out of the Drive", async () => {
		const { cameFrom } = await import("./components/office-editor");
		const here = { origin: "https://files.example.com", href: "https://files.example.com/s/guest/edit?place=1&item=5" };
		const folder = "https://files.example.com/s/guest/?place=1&item=2";
		expect(cameFrom(folder, here, "/s/guest")).toBe(folder);
		for (const other of ["", here.href, "https://files.example.com/", "https://files.example.com.evil.example/s/guest/", "https://mail.example.com/"])
			expect(cameFrom(other, here, "/s/guest")).toBe("/s/guest/");
	});

	test("shows its page to a guest who is signed in", () => {
		Object.assign(location, { pathname: "/s/guest/sketch", search: "?place=1&item=5" });
		expect(at([])).toBe("The sketch 5 in 1");
	});
});
