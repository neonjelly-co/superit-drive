// Superit Office in the list of editors (editors.ts): documents, spreadsheets and presentations.
import { FileSpreadsheet, FileText, Presentation } from "lucide-react";
import { ApiError, pagesRoot } from "./api";
import { OfficeEditor } from "./components/office-editor";
import type { Editor } from "./editors";
import { t } from "./i18n";
import { uploadNew } from "./uploads";

/** Uploads a blank file, which the Drive has as a template (for guests too, at an address they can reach), under its name in the page's language. */
const blank = (template: string, name: () => string) => async (placeId: number, folderId: number | null) => {
	const res = await fetch(`${pagesRoot()}/templates/${template}`);
	if (!res.ok) throw new ApiError(res.status, t.editors.couldNotStart);
	return uploadNew(placeId, folderId, await res.blob(), name());
};

export const officeEditor: Editor = {
	name: "office",
	page: "edit",
	newFiles: [
		{ name: "document", label: () => t.office.document, icon: FileText, make: blank("blank.docx", () => t.office.untitledDocument) },
		{ name: "spreadsheet", label: () => t.office.spreadsheet, icon: FileSpreadsheet, make: blank("blank.xlsx", () => t.office.untitledSpreadsheet) },
		{ name: "presentation", label: () => t.office.presentation, icon: Presentation, make: blank("blank.pptx", () => t.office.untitledPresentation) },
	],
	Page: OfficeEditor,
};
