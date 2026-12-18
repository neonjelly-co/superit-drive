import { useQuery } from "@tanstack/react-query";
import { useEffect, useRef } from "react";
import { api } from "../api";
import { t } from "../i18n";

/** The place and the file an /edit address names, or null when it does not. */
export function editAddress(): { placeId: number; itemId: number } | null {
	if (window.location.pathname !== "/edit") return null;
	const query = new URLSearchParams(window.location.search);
	const placeId = Number(query.get("place"));
	const itemId = Number(query.get("item"));
	if (!Number.isSafeInteger(placeId) || placeId <= 0 || !Number.isSafeInteger(itemId) || itemId <= 0) return null;
	return { placeId, itemId };
}

/**
 * The editor page: the editor fills the screen, and its own title bar shows the file's name (where it can be renamed)
 * and the close button. The token is posted into the editor's frame, never put in the address. Closing the editor goes
 * back to the folder the person came from; when the file cannot be opened, a button under the reason does.
 */
export function OfficeEditor({ placeId, itemId }: { placeId: number; itemId: number }) {
	const session = useQuery({
		queryKey: ["office-file", placeId, itemId],
		queryFn: () => api.openInOffice(placeId, itemId),
		retry: false,
	});
	const form = useRef<HTMLFormElement>(null);
	const posted = useRef(false);

	useEffect(() => {
		if (!session.data || posted.current) return;
		posted.current = true;
		form.current?.submit();
	}, [session.data]);

	useEffect(() => {
		if (!session.data) return;
		let origin = "";
		try {
			origin = new URL(session.data.editorUrl).origin;
		} catch {
			return;
		}
		const onMessage = (event: MessageEvent) => {
			if (event.origin !== origin) return;
			const data = typeof event.data === "string" ? parse(event.data) : event.data;
			const id = data && typeof data === "object" && "MessageId" in data ? String(data.MessageId) : "";
			if (id === "UI_Close" || event.data === "UI_Close") back();
		};
		window.addEventListener("message", onMessage);
		return () => window.removeEventListener("message", onMessage);
	}, [session.data]);

	return (
		<div className="flex h-dvh flex-col bg-background text-foreground">
			{session.isError ? (
				<div className="flex flex-col items-start gap-4 p-6">
					<p className="text-sm text-muted-foreground">{session.error instanceof Error ? session.error.message : t.office.couldNotOpen}</p>
					<button type="button" onClick={back} className="rounded-md border border-border bg-card px-3 py-1.5 text-sm font-medium hover:bg-muted">
						{t.office.back}
					</button>
				</div>
			) : (
				<>
					<iframe name="office-frame" title={session.data?.name ?? t.office.opening} className="min-h-0 w-full flex-1 border-0" allow="clipboard-read; clipboard-write; fullscreen" />
					{session.data && (
						<form ref={form} method="post" action={session.data.editorUrl} target="office-frame" className="hidden">
							<input type="hidden" name="access_token" value={session.data.accessToken} />
							<input type="hidden" name="access_token_ttl" value={String(session.data.accessTokenTtl)} />
						</form>
					)}
				</>
			)}
		</div>
	);
}

function parse(data: string): unknown {
	try {
		return JSON.parse(data);
	} catch {
		return data;
	}
}

function back() {
	if (window.history.length > 1) window.history.back();
	else window.location.assign("/");
}
