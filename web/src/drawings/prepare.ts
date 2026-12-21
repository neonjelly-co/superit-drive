/** The folder of Excalidraw's fonts below the page (vite-excalidraw.ts). */
declare const __EXCALIDRAW_ASSETS__: string;

/** What Excalidraw reads as it starts, and for what it exports. The interface's files are below root. */
export function prepare(root: string) {
	Object.assign(window, {
		EXCALIDRAW_ASSET_PATH: new URL(`${root}/${__EXCALIDRAW_ASSETS__}`, window.location.origin).href,
		EXCALIDRAW_EXPORT_SOURCE: "Superit Drive",
	});
}
