import { useSyncExternalStore } from "react";
import { ApiError, api } from "./api";
import { t } from "./i18n";

/** A new file the New menu can make. */
export type OfficeKind = "document" | "spreadsheet" | "presentation";

let extensions: readonly string[] = [];
const listeners = new Set<() => void>();

/** Remembers which extensions open in the editor, so a file's name can link there. */
export function setOfficeExtensions(next: readonly string[]) {
	extensions = next;
	for (const listener of listeners) listener();
}

function subscribe(listener: () => void) {
	listeners.add(listener);
	return () => listeners.delete(listener);
}

/**
 * The editor page for one file. The place and the file are query values: the page's scripts are addressed relative to
 * it, and a path such as /edit/1/2 would make the browser ask for them under /edit/1/.
 */
export function officeHref(placeId: number, itemId: number) {
	return `/edit?place=${placeId}&item=${itemId}`;
}

/** Whether a file's name is one the editor opens. A name that starts with its only dot has no extension. */
export function useOfficeFile(name: string): boolean {
	const list = useSyncExternalStore(subscribe, () => extensions);
	const dot = name.lastIndexOf(".");
	if (dot <= 0) return false;
	return list.includes(name.slice(dot + 1).toLowerCase());
}

const blanks: Record<OfficeKind, { file: string; name: () => string }> = {
	document: { file: "blank.docx", name: () => t.office.untitledDocument },
	spreadsheet: { file: "blank.xlsx", name: () => t.office.untitledSpreadsheet },
	presentation: { file: "blank.pptx", name: () => t.office.untitledPresentation },
};

/**
 * Uploads a blank document, spreadsheet or presentation into a folder (null: the place's top folder) and returns the
 * new item's id. A name already there keeps both. A busy Drive is asked again with the same turn.
 */
export async function createOfficeFile(placeId: number, folderId: number | null, kind: OfficeKind): Promise<number> {
	const blank = blanks[kind];
	const res = await fetch(`/templates/${blank.file}`);
	if (!res.ok) throw new ApiError(res.status, t.office.couldNotStart);
	const file = new File([await res.blob()], blank.name());
	const turn = crypto.randomUUID().replaceAll("-", "").slice(0, 32);
	for (let tries = 0; tries < 8; tries++) {
		try {
			const uploaded = await api.upload(placeId, folderId, file, blank.name(), "keep-both", turn, () => {});
			return uploaded.id;
		} catch (e) {
			if (e instanceof ApiError && e.more.busy) {
				await new Promise((resolve) => setTimeout(resolve, (e.more.retryAfter ?? 2) * 1000));
				continue;
			}
			throw e;
		}
	}
	throw new ApiError(503, t.office.couldNotStart);
}
