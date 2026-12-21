// Drawings in the list of editors (editors.ts): .excalidraw files, drawn in Superit Whiteboard, which is Excalidraw.
import { Shapes } from "lucide-react";
import { lazy } from "react";
import { pagesRoot } from "../api";
import type { Editor } from "../editors";
import { t } from "../i18n";
import { uploadNew } from "../uploads";

/** The folder of Excalidraw's fonts below the page (vite-excalidraw.ts). */
declare const __EXCALIDRAW_ASSETS__: string;

/** A drawing with nothing in it, as Excalidraw writes one. */
const empty = JSON.stringify({ type: "excalidraw", version: 2, source: "Superit Drive", elements: [], appState: {}, files: {} }, null, 2);

export const drawingsEditor: Editor = {
	name: "drawings",
	page: "drawing",
	newFiles: [
		{
			name: "drawing",
			label: () => t.drawings.drawing,
			icon: Shapes,
			make: (placeId, folderId) => uploadNew(placeId, folderId, new Blob([empty]), t.drawings.untitled),
		},
	],
	// Excalidraw is ten times the rest of the interface: it is loaded on its own page only.
	Page: lazy(() => {
		// Read by Excalidraw as it starts, and for what it exports.
		Object.assign(window, {
			EXCALIDRAW_ASSET_PATH: new URL(`${pagesRoot()}/${__EXCALIDRAW_ASSETS__}`, window.location.origin).href,
			EXCALIDRAW_EXPORT_SOURCE: "Superit Drive",
		});
		return import("./page");
	}),
};
