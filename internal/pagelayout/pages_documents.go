package pagelayout

// The document pages a user arranges: a matter's Files tab, a single file's page and
// the storage admin page.
// The document editor is left out: its page is the editing frame with a one-line bar
// over it and has no panels to arrange. Doc Tender's pages are declared by Doc Tender.

// Document page layout keys.
const (
	MatterFilesPageID = "matter-files"
	FileStoragePageID = "file-storage"
	FilePageID        = "files-file"
)

// Matter Files panels.
const (
	PanelFilesUpload  = "upload"
	PanelFilesFolders = "folders"
	PanelFilesList    = "files"
)

// Single file page panels. The ids differ from the Files tab's so the shared panel
// template can tell them apart.
const (
	PanelFileSummary = "file-summary"
	PanelFileDetails = "file-details"
	PanelFileActions = "file-actions"
	// Versions and History came later, so a layout saved before them shows them last.
	PanelFileVersions = "file-versions"
	PanelFileHistory  = "file-history"
)

// Storage admin panels.
const (
	PanelStorageBackends = "backends"
	PanelStorageMoves    = "moves"
	PanelStorageAlerts   = "alerts"
)

// MatterFilesLayout declares a matter's Files tab: Upload, Folders (with search) and
// the file list, one under another in the main column as the page has always shown them.
func MatterFilesLayout() Page {
	return Page{ID: MatterFilesPageID, Title: "Matter files", Panels: []Panel{
		{ID: PanelFilesUpload, Title: "Upload"},
		{ID: PanelFilesFolders, Title: "Folders"},
		{ID: PanelFilesList, Title: "Files"},
	}}
}

// FileStorageLayout declares the storage admin page: backends, moves and alerts, in
// the main column. The page is for admins only, so only admins keep layouts of it.
func FileStorageLayout() Page {
	return Page{ID: FileStoragePageID, Title: "Files and storage", Admin: true, Panels: []Panel{
		{ID: PanelStorageBackends, Title: "Storage backends"},
		{ID: PanelStorageMoves, Title: "Move files"},
		{ID: PanelStorageAlerts, Title: "Storage alerts"},
	}}
}

// FileLayout declares one file's page (/files/{file_id}): the summary with Doc
// Tender's notes, the file's details, the actions (Open, Download, and for a person
// who can change the file its name, folder, status, category and matter), its versions
// and its history, one under another in the main column.
func FileLayout() Page {
	return Page{ID: FilePageID, Title: "File", Panels: []Panel{
		{ID: PanelFileSummary, Title: "Summary"},
		{ID: PanelFileDetails, Title: "Details"},
		{ID: PanelFileActions, Title: "Actions"},
		{ID: PanelFileVersions, Title: "Versions"},
		{ID: PanelFileHistory, Title: "History"},
	}}
}

// DocumentPages is every document page, for the core to register at start.
func DocumentPages() []Page { return []Page{MatterFilesLayout(), FileStorageLayout(), FileLayout()} }
