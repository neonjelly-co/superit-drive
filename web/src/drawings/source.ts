// Where a drawing's page gets the drawing from: the Drive, by the address that a member, a guest or a visitor has for it.
import { ApiError, api, pagesRoot } from "../api";
import { lang, t } from "../i18n";
import type { Drive } from "./connection";

export type Source = Drive & {
	/** The address the file downloads from. */
	download: string;
	/** The page to go to when the one that led here is not known. */
	home: string;
};

/** A guest or a visitor gets an opening the first time, and brings it along: connecting again is not opening again. */
function opened(ask: (opening?: string) => Promise<{ name: string; canWrite: boolean; opening?: string }>, address: string): Drive {
	let opening: string | undefined;
	return {
		ask: async () => {
			const answer = await ask(opening);
			opening = answer.opening;
			return answer;
		},
		connect: () => {
			const at = new URL(address, window.location.origin.replace(/^http/, "ws"));
			at.searchParams.set("lang", lang);
			if (opening) at.searchParams.set("opening", opening);
			return new WebSocket(at.href);
		},
	};
}

/** For a member, or for a guest on the guests' page. */
export const inPlace = (placeId: number, itemId: number): Source => ({
	...opened((opening) => api.drawing(api.drawingAddress(placeId, itemId), opening), api.drawingAddress(placeId, itemId)),
	download: api.downloadUrl(placeId, itemId),
	home: pagesRoot() ? `./?place=${placeId}&item=${itemId}` : "./",
});

/** For a visitor, by the address of their page: /s/{token}/items/{item}/drawing. */
export function throughLink(page: URL): Source {
	const file = page.pathname.replace(/\/drawing\/?$/, "");
	const live = `${file}/drawing/live`;
	const chosen = page.searchParams.get("lang");
	const keep = chosen ? `?lang=${encodeURIComponent(chosen)}` : "";
	return {
		...opened(async (opening) => {
			try {
				return await api.drawing(live, opening);
			} catch (error) {
				// The Drive answers a visitor in pages, where it is not the drawing itself that answers.
				if (!(error instanceof ApiError)) throw error;
				if (error.status === 404) throw new ApiError(404, t.drawings.linkOver);
				throw error.status > 0 && error.more.unsaid ? new ApiError(error.status, t.drawings.busy) : error;
			}
		}, live),
		download: `${file}/download${keep}`,
		home: `${file}${keep}`,
	};
}
