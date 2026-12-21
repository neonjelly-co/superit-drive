// Excalidraw opens a drawing dropped on it in place of the one that is there, and so it does a PNG or SVG that was
// exported with its drawing in it. Here that would put another file's content over this one, so an image is only ever an
// image: what makes it a drawing is taken out before Excalidraw sees it.

const PNG = [0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a];
const DRAWING = "application/vnd.excalidraw";

/** A PNG without the texts in it (its tEXt chunks), one of which is the drawing. Anything else is returned as it is. */
export function withoutTexts(png: Uint8Array<ArrayBuffer>): Uint8Array<ArrayBuffer> {
	if (!PNG.every((b, i) => png[i] === b)) return png;
	const kept: Uint8Array<ArrayBuffer>[] = [png.subarray(0, 8)];
	const view = new DataView(png.buffer, png.byteOffset, png.byteLength);
	for (let at = 8; at < png.length; ) {
		// A chunk: its length, its name, that many bytes, a checksum.
		const size = at + 8 <= png.length ? 12 + view.getUint32(at) : Number.POSITIVE_INFINITY;
		if (at + size > png.length) return png;
		if (String.fromCharCode(...png.subarray(at + 4, at + 8)) !== "tEXt") kept.push(png.subarray(at, at + size));
		at += size;
	}
	const out = new Uint8Array(kept.reduce((n, k) => n + k.length, 0));
	let at = 0;
	for (const k of kept) {
		out.set(k, at);
		at += k.length;
	}
	return out;
}

/** What Excalidraw may be given of a dropped file: an image with no drawing in it, or null when it is no image. */
export async function onlyImage(file: File): Promise<File | null> {
	if (!file.type.startsWith("image/")) return null;
	const as = (content: BlobPart) => new File([content], file.name, { type: file.type, lastModified: file.lastModified });
	if (file.type === "image/png") return as(withoutTexts(new Uint8Array(await file.arrayBuffer())));
	if (file.type === "image/svg+xml") return as((await file.text()).replaceAll(DRAWING, "application/x-was-a-drawing"));
	return file;
}
