// The editors: what opens a kind of file in the browser to work on it, such as Superit Office. Each is one entry of
// `editors`, and the New buttons, the files' names and their details, and the guests' page all read the list. The Drive
// has its own side of it (internal/server/editors.go), and says which of them are available, and which files each
// opens.
import { useQuery } from "@tanstack/react-query";
import type { LucideIcon } from "lucide-react";
import { type ComponentType, useEffect, useSyncExternalStore } from "react";
import { api, pagesRoot } from "./api";
import { drawingsEditor } from "./drawings";
import { officeEditor } from "./office";

/** A kind of new file that an editor makes: one button of New. */
export type NewFile = {
	name: string;
	label: () => string;
	icon: LucideIcon;
	/** Makes one in a folder (null: the place's top folder), never in place of another file, and returns its id. */
	make: (placeId: number, folderId: number | null) => Promise<number>;
};

export type Editor = {
	/** What the Drive calls it. */
	name: string;
	/** The last part of its page's address. */
	page: string;
	newFiles: readonly NewFile[];
	/** Its page, for one file, filling the screen. A large one is loaded when it is opened (React's lazy). */
	Page: ComponentType<{ placeId: number; itemId: number }>;
};

/** Every editor the interface knows. Which open here, and what, is for the Drive to say. */
export const editors: Editor[] = [officeEditor, drawingsEditor];

/** The files each available editor opens, by their extensions, under the editor's name. */
let available: ReadonlyMap<string, readonly string[]> = new Map();
const listeners = new Set<() => void>();

/** Remembers which editors are available. */
export function setAvailable(list: readonly { name: string; extensions: readonly string[] }[]) {
	available = new Map(list.map((e) => [e.name, e.extensions]));
	for (const listener of listeners) listener();
}

function subscribe(listener: () => void) {
	listeners.add(listener);
	return () => listeners.delete(listener);
}

const useAvailable = () =>
	useSyncExternalStore(
		subscribe,
		() => available,
		() => available,
	);

/** Asks the Drive which editors are available to whoever is signed in, now and then again. */
export function useEditorList() {
	const { data } = useQuery({ queryKey: ["editors"], queryFn: api.editors, staleTime: 60_000 });
	useEffect(() => {
		if (data) setAvailable(data);
	}, [data]);
}

/** The editor that opens a file of this name, if any. A name that starts with its only dot has no extension. */
export function useEditorOf(name: string): Editor | undefined {
	const now = useAvailable();
	const dot = name.lastIndexOf(".");
	if (dot <= 0) return undefined;
	const extension = name.slice(dot + 1).toLowerCase();
	return editors.find((e) => now.get(e.name)?.includes(extension));
}

/** What New offers: every kind of file an available editor makes. */
export function useNewFiles(): { editor: Editor; file: NewFile }[] {
	const now = useAvailable();
	return editors.filter((e) => now.has(e.name)).flatMap((editor) => editor.newFiles.map((file) => ({ editor, file })));
}

/** Makes a new file in a folder and opens it in its editor. */
export async function startNew({ editor, file }: { editor: Editor; file: NewFile }, placeId: number, folderId: number | null) {
	window.location.assign(editorHref(editor, placeId, await file.make(placeId, folderId)));
}

/**
 * An editor's page for one file, for a member or a guest. The place and the file are query values: the page's scripts
 * are addressed relative to it, and a path such as /edit/1/2 would make the browser ask for them under /edit/1/.
 */
export const editorHref = (editor: Editor, placeId: number, itemId: number) => `${pagesRoot()}/${editor.page}?place=${placeId}&item=${itemId}`;

/** The editor and the file that the page's address names, or null when it is not an editor's page. */
export function editorAddress(): { editor: Editor; placeId: number; itemId: number } | null {
	const editor = editors.find((e) => window.location.pathname === `${pagesRoot()}/${e.page}`);
	if (!editor) return null;
	const query = new URLSearchParams(window.location.search);
	const placeId = Number(query.get("place"));
	const itemId = Number(query.get("item"));
	if (!Number.isSafeInteger(placeId) || placeId <= 0 || !Number.isSafeInteger(itemId) || itemId <= 0) return null;
	return { editor, placeId, itemId };
}
