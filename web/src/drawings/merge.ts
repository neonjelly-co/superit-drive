// What others drew, made ready for Excalidraw's own reconcileElements, which puts it into the drawing on the page.
import { generateKeyBetween } from "fractional-indexing";
import { type Element, stands } from "./connection";

/** An element with its place among the others: text that sorts (internal/drawings/order.go). */
type Placed = Element & { index?: string | null };

/**
 * Of others' elements those that stand against the ones here, but for the ones in this person's hand (busy).
 *
 * And no two are left with the same index. Excalidraw would give one of them another, as a change that nobody made, and
 * in each browser one of its own. In the drawing the Drive sees to it (order.go): so an element that comes has its place
 * for sure, and one here with the same is this person's own that the Drive has not settled yet, or one that it has
 * forgotten. That one makes way until the Drive says where it goes, and nothing is noted as changed.
 */
export function ready<T extends Placed>(here: readonly T[], coming: readonly T[], busy: ReadonlySet<string | undefined>): T[] {
	const mine = new Map(here.map((e) => [e.id, e]));
	const come = coming.filter((e) => {
		const own = mine.get(e.id);
		return !own || (!busy.has(e.id) && stands(e, own));
	});
	const replaced = new Set(come.map((e) => e.id));
	const places = new Set(come.map((e) => e.index));
	const stay = here.filter((e) => !replaced.has(e.id));
	const inTheWay = stay.filter((e) => e.index && places.has(e.index));
	if (inTheWay.length > 0) {
		const taken = [...stay, ...come].flatMap((e) => e.index || []).sort((a, b) => (a < b ? -1 : a > b ? 1 : 0));
		for (const e of inTheWay) {
			const next = taken.findIndex((index) => index > (e.index as string));
			const index = generateKeyBetween(e.index as string, taken[next]);
			taken.splice(next < 0 ? taken.length : next, 0, index);
			// The very object the drawing has, which may be in this person's hand.
			(e as { index?: string | null }).index = index;
		}
	}
	return come;
}
