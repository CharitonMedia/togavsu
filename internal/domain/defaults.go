package domain

import (
	"encoding/json"
	"slices"
	"time"

	"github.com/CharitonMedia/togavsu/internal/moduleproxy"
)

// Named product defaults. Settings and seed read these so the literal lives in one place.
const (
	MatterNumberFormat    = "YYYY-NNNN"
	LawCraftCommit        = "6cf372f75e1fcd95bf190b72827eb41bd2ab4f90"
	AvailableDatesTitle   = "AVAILABLE DATES FOR HEARING"
	AvailableDatesPurpose = "one day trial"
	LabelingModel         = "gpt-6.1-sol"
	StaffPortalLabel      = "Staff portal"
	NamingPattern         = "<clientlast>-<matter#>-<what-it-is>-<doc-date>.<ext>"
	// MarketplaceAddress is the public Togavsu marketplace, where a new install looks for modules.
	MarketplaceAddress = "https://marketplace.togavsu.com"
	// InvoicesDueSoonDays is the invoices.due_soon module event window (PRD batch 3,
	// CORE-41): each open invoice due today or in the next 14 days. It is part of the
	// module event contract, so modules can pick their own reminder days inside it.
	InvoicesDueSoonDays = 14
	// NANPNationalDigits is a US or Canadian number without its country code. Phone
	// lookup (CORE-43) reads a stored number of this length as +1 and the number.
	NANPNationalDigits = 10
)

// Registry fallbacks. Practice uses these only when the settings registry is absent.
// The catalog defaults in the settings package are these same values.
const (
	// DocTenderSummaryChars is the most characters a Doc Tender summary may have; it is
	// read on hover (the PMS's label_acceptable).
	DocTenderSummaryChars = 600
	// DocTenderRuleHeadChars is how much of a document's start the category rules read
	// (the PMS reads the first 300 characters).
	DocTenderRuleHeadChars = 300
	// DocTenderLayaTextChars is how much of a document the category model reads: it was
	// trained on the file name and the first 6,000 characters.
	DocTenderLayaTextChars      = 6000
	ConflictScoreMinimum        = 60
	ConflictAdditionalNamesMax  = 20
	ConflictNameMaxChars        = 200
	BillingTimeIncrementMinutes = 6
	SearchMinChars              = 2
	SearchHitsAll               = 5
	SearchHitsScope             = 8
	ActivityWindowDays          = 30
	ActivityPageSize            = 100
	NotesPageSize               = 25
	NotesPageSizeMax            = 200
	APIMaxPageSize              = 200
	APIPageSizeDefault          = 50
	APIPageSizeMin              = 1
	APIPageSizeCeiling          = 10000
)

// StateCaseNumberMax is the longest state case number a matter takes, in characters.
const StateCaseNumberMax = 200

// Matter page panels: how many rows each area panel shows, and the calendar window it
// reads (months back and years ahead of today). Fixed display bounds, not firm settings.
const (
	MatterPanelRows        = 25
	MatterEventsMonthsBack = 3
	MatterEventsYearsAhead = 1
	MatterRecentRows       = 6
	MatterPeopleRows       = 5
	MatterUpcomingRows     = 5
	MatterPartyChoices     = 50
	// MatterFilesCountMax caps the matter page's file count; more shows as "1000+".
	MatterFilesCountMax = 1000
)

// Page layouts off home: a page's panels sit in two columns, main and side, on the same
// 12-column grid as home, one row high each. PanelUnplaced orders a panel the saved
// layout does not name after the named ones. Fixed geometry, not firm settings.
const (
	PanelMainX      = 0
	PanelMainW      = 8
	PanelSideX      = 8
	PanelSideW      = 4
	PanelHeight     = 1
	PanelUnplaced   = 10000
	PanelItemMaxLen = 128
)

// Time screen bounds that match the PMS. TimersActiveMax is the default of the
// billing.timers_active_max setting (the PMS allows three); the others are fixed:
// how many entries the time table shows, newest first, the most hours one entry holds, and
// the smallest time increment (to the minute).
const (
	TimersActiveMax         = 3
	TimeScreenRowsMax       = 500
	TimeEntryHoursMax       = 24
	TimeIncrementMinutesMin = 1
)

// Fixed API bounds, not firm settings: the contract's Idempotency-Key maxLength, and the
// shortest provider key whose last four characters the AI tab shows.
const (
	IdempotencyKeyMaxChars = 200
	KeyHintMinChars        = 8
)

// IntakeAdoptionMaxRequests is the most saved requests one adoptIntakeWorkflow call names.
// It is the contract's maxItems, not a firm setting.
const IntakeAdoptionMaxRequests = 50

// IntakeAdoptionChargeWait is how long a card charge's reservation counts as a request
// still running. adoptIntakeWorkflow refuses to move a younger one and asks for a retry;
// an older one has no outcome on record and moves as it is.
const IntakeAdoptionChargeWait = 2 * time.Minute

// Pasu task and handoff wire bounds, not firm settings.
const (
	PasuTaskInitialVersion = 1
	PasuTaskTitleMaxChars  = 250
	PasuTaskTextMaxChars   = 16000
	PasuTaskLaneMaxChars   = 80
	// Colors that tell people apart on the boards (pasu-board.css, data-tint).
	PasuPersonTints = 8
	// A due date further off than this is shown with its year.
	PasuPlainDueDays      = 180
	PasuInboxKeyMaxChars  = 100
	PasuTaskFirstDateYear = 1
)

// Pasu assistant plan and stage-run bounds (PASU-08), not firm settings.
const (
	PasuAssistantTitleMaxChars  = 250
	PasuAssistantTextMaxChars   = 4000
	PasuAssistantNameMaxChars   = 160
	PasuAssistantMaxStages      = 6
	PasuAssistantInputMaxBytes  = 1 << 18
	PasuAssistantOutputMaxChars = 64000
	PasuAssistantStageLease     = 10 * time.Minute
	PasuAssistantStageLinkCount = 2
	// PasuAssistantOrdinaryObjectiveMinWords is how many remaining office words
	// an objective needs before the planner treats it as ordinary work.
	PasuAssistantOrdinaryObjectiveMinWords = 2
	// PasuAssistantFormStageRows is how many optional stage rows the Bots form shows.
	PasuAssistantFormStageRows = 3
)

// Pasu native chat wire bounds (PASU-06). Contract ceilings, not firm settings.
const (
	// PasuChatTextMaxChars bounds one message body and the saved draft.
	PasuChatTextMaxChars = 16000
	// PasuVoiceMaxSeconds is how long a person can talk into the chat box in one go, about as
	// much as one message holds. PasuVoiceMaxBytes is the sound of that at the most that a
	// browser records, and under what every provider takes at once.
	PasuVoiceMaxSeconds = 15 * 60
	PasuVoiceMaxBytes   = 16 << 20
	// PasuChatAttachmentsMax caps the file references one message may carry.
	PasuChatAttachmentsMax = 8
	// PasuChatAttachmentMaxBytes is the largest file that chat reads for a model.
	PasuChatAttachmentMaxBytes = 32 << 20
	// PasuChatDocumentsMaxChars bounds the words of all the documents one message goes out
	// with, about 150 pages.
	PasuChatDocumentsMaxChars = 400000
	// PasuChatFolderMaxChars bounds the name of a folder of chats.
	PasuChatFolderMaxChars = 60
	// A person, and the firm, may keep this many saved prompts, of this length.
	PasuChatPromptsMax          = 50
	PasuChatPromptTitleMaxChars = 80
	// PasuChatContextMaxChars bounds how much conversation history one send
	// places in the model prompt.
	PasuChatContextMaxChars = 60000
	// PasuChatHistoryMessages caps how many recent messages the prompt may span.
	PasuChatHistoryMessages = 40
	// PasuChatTitleMaxChars bounds a conversation's name.
	PasuChatTitleMaxChars = 120
	// PasuChatAutoTitleChars is how much of the first message names a conversation.
	PasuChatAutoTitleChars = 60
	// PasuChatSearchMaxChars bounds what one search of the conversations may ask for.
	PasuChatSearchMaxChars = 200
	// PasuChatSystemPromptMaxChars bounds what a chat, a person or the firm tells the model
	// before every message.
	PasuChatSystemPromptMaxChars = 20000
	// The widest range that any provider takes for each setting of a chat. A provider with a
	// narrower one refuses the message itself.
	PasuChatTemperatureMax = 2.0
	PasuChatTopPMax        = 1.0
	PasuChatPenaltyMax     = 2.0
	PasuChatTopKMax        = 1000
	PasuChatMaxTokensMax   = 1000000
	PasuChatStopMax        = 4
	PasuChatStopMaxChars   = 100
	// PasuChatStreamBeat is how often a page that watches a reply hears that it is still
	// being written, and has its access checked again.
	PasuChatStreamBeat = 10 * time.Second
	// PasuChatStopWait is how long a stop waits for the words so far to be saved, and
	// PasuChatStopLook how often it looks.
	PasuChatStopWait = 2 * time.Second
	PasuChatStopLook = 20 * time.Millisecond
)

// Pasu assistant and worker runtime bounds and default budgets (PASU-07).
const (
	PasuBotNameMaxChars          = 120
	PasuBotRoleMaxChars          = 120
	PasuBotDescMaxChars          = 1000
	PasuBotInstructionsMaxChars  = 8000
	PasuBotInputMaxChars         = 16000
	PasuBotICMPathMaxChars       = 180
	PasuBotICMContentMaxChars    = 32000
	PasuBotICMHistoryMax         = 25
	PasuBotICMKeptVersions       = 5 // how many earlier versions of a note can be read and brought back
	PasuBotDefaultConcurrentJobs = 2
	PasuBotMaxConcurrentJobs     = 16
	PasuBotMinConcurrentJobs     = 1
	PasuBotDefaultCPUPercent     = 80
	PasuBotMinCPUPercent         = 10
	PasuBotMaxCPUPercent         = 100
	PasuBotDefaultMemoryMB       = 2048
	PasuBotDefaultMemoryWarnMB   = 1024
	PasuBotMinMemoryMB           = 64
	PasuBotMaxMemoryMB           = 65536
	PasuBotDefaultVRAMMB         = 4096
	PasuBotMaxVRAMMB             = 131072
	PasuBotDefaultMaxTokens      = 8000
	PasuBotMinMaxTokens          = 256
	PasuBotMaxTokensCeiling      = 128000
	PasuBotDefaultRunSeconds     = 120
	PasuBotMinRunSeconds         = 5
	PasuBotMaxRunSeconds         = 3600
	PasuBotDefaultSoftTarget     = 10
	PasuBotMaxSoftTarget         = 500
	PasuBotBytesPerMiB           = 1024 * 1024
	PasuBotVersionInitial        = 1
	PasuBotSecond                = time.Second
	// PasuBotPictureMaxBytes and PasuBotPictureMaxSide bound the picture that a bot has as its face.
	PasuBotPictureMaxBytes = 256 << 10
	PasuBotPictureMaxSide  = 512
	// PasuChatSnippetChars is how much of the last message shows beside a bot.
	PasuChatSnippetChars = 120
	// PasuBotWritesFor is how long an unsettled reply shows its bot at work. One that a restart
	// cut off would otherwise show it forever.
	PasuBotWritesFor = 30 * time.Minute
	// PasuOffersMax is how many things a bot may offer in one answer, enough for a list that
	// somebody talked through. PasuOfferTasks is how many tasks it is shown,
	// PasuOfferTaskRefChars how much of a task's ID names it there, and PasuOfferTextChars how
	// long a note or a task's details may be.
	PasuOffersMax         = 25
	PasuOfferTasks        = 40
	PasuOfferTaskRefChars = 8
	PasuOfferTextChars    = 500
	// PasuBotSeesDaysMax is how many days of tasks and dates a job may see, and PasuBotSeesLines
	// how many lines of each kind.
	PasuBotSeesDaysMax = 31
	PasuBotSeesLines   = 100
	PasuBotDay         = 24 * time.Hour
	// PasuSchedulesMax is how many regular jobs one person may have, and PasuScheduleFails after
	// how many failures in a row one stops.
	PasuSchedulesMax  = 40
	PasuScheduleFails = 3
	// PasuScheduleMonthDays is the last day of the month that a regular job may name, and
	// PasuScheduleLook how many days ahead its next time is looked for: over a month's end.
	PasuScheduleMonthDays = 31
	PasuScheduleLook      = 62
	// PasuMeetingMaxHours is how long a bot listens to one meeting. A piece of one is about
	// PasuMeetingPieceSeconds long and at most PasuMeetingPieceMaxSeconds, and so is the
	// introduction round; PasuMeetingPieceMaxBytes is that much sound at the most that a
	// browser makes of it.
	PasuMeetingMaxHours        = 5
	PasuMeetingPieceSeconds    = 60
	PasuMeetingPieceMaxSeconds = 180
	PasuMeetingPieceMaxBytes   = 8 << 20
	PasuMeetingPiecesMax       = 1000
	PasuMeetingTitleMaxChars   = 120
	// PasuMeetingBefore is how many lines that were read already go along with new ones,
	// PasuMeetingReadChars how much of a meeting one reading at its end holds, and
	// PasuMeetingOpenTasks how many open tasks a reading is shown.
	PasuMeetingBefore    = 40
	PasuMeetingReadChars = 300000
	PasuMeetingOpenTasks = 80
	// PasuMeetingSilence is how long after the last sign of its page a meeting ends by
	// itself, PasuMeetingLate how long its end waits for a piece that never came, and
	// PasuMeetingGiveUp how long for a model that doesn't answer.
	PasuMeetingSilence = 45 * time.Minute
	PasuMeetingLate    = time.Hour
	PasuMeetingGiveUp  = 48 * time.Hour
	// PasuMeetingRetry is the first wait before a model is asked again and PasuMeetingRetryMax
	// the longest. PasuMeetingLong is MaxHours as a duration.
	PasuMeetingRetry    = 10 * time.Second
	PasuMeetingRetryMax = 10 * time.Minute
	PasuMeetingLong     = PasuMeetingMaxHours * time.Hour
	PasuMeetingPiece    = PasuMeetingPieceMaxSeconds * time.Second
	// PasuMeetingCalendarDays is how far ahead the model is shown the days, and
	// PasuMeetingDueYears how far ahead a due day may lie. PasuMeetingQuoteChars is how much
	// of what was said a card holds, PasuMeetingLineChars how long a line gets before the
	// same voice starts another one, PasuMeetingSummaryLines how long the summary is, and
	// PasuMeetingNearLines how far from its quote a name may have been said.
	// PasuMeetingShortName is the fewest letters that a shortened
	// first name has, as in Pat for Patrick.
	PasuMeetingCalendarDays = 21
	PasuMeetingDueYears     = 2
	PasuMeetingQuoteChars   = 300
	PasuMeetingLineChars    = 400
	PasuMeetingSummaryLines = 8
	PasuMeetingNearLines    = 6
	PasuMeetingShortName    = 3
	// GrokTermsMax and GrokTermChars are xAI's limits on the terms that Grok listens for.
	GrokTermsMax  = 100
	GrokTermChars = 50
	// PasuMeetingWork is the longest that one turn of work on a meeting may take.
	PasuMeetingWork = 30 * time.Minute
	// PasuReadyPlansDays and PasuReadyWatchesDays are the days that the ready-made day planner
	// and deadline watcher see.
	PasuReadyPlansDays   = 7
	PasuReadyWatchesDays = 3
)

// Pasu shared project workspace bounds (PASU-10).
const (
	PasuProjectVersionInitial       = 1
	PasuProjectTitleMaxChars        = 160
	PasuProjectDescMaxChars         = 2000
	PasuProjectInstructionsMaxChars = 16000
	PasuProjectNoteMaxChars         = 500
	PasuProjectEntityNameMaxChars   = 120
	PasuProjectMessageMaxChars      = 16000
	PasuProjectHistoryMax           = 50
	PasuProjectMaxEntities          = 64
	PasuProjectMaxRelatedMatters    = 32
	PasuProjectMaxSources           = 128
	PasuProjectMaxTasks             = 256
	PasuProjectMaxMessages          = 500
	PasuProjectDefaultPageLimit     = 50
	PasuProjectMaxPageLimit         = 200
	PasuProjectDraftNameMaxChars    = 160
	PasuProjectMaxDrafts            = 128
	PasuProjectMaxDraftVersions     = 50
	PasuProjectSourceMaxBytes       = 1 << 18
)

// Module API update bounds (CORE-03 to CORE-07). Contract ceilings, not firm settings.
const (
	NotificationTitleMaxChars = 200
	ModuleMailSubjectMaxChars = 200
	ModuleMailTextMaxChars    = 20000
	ModuleMailRecipientMax    = 20
	ModuleSecretMaxPerModule  = 512
	ModuleSecretMaxBytes      = 16 << 10
	DirectoryIDsMax           = 100
	SidebarDefaultOrder       = 1000
	InboundWebhookMaxBytes    = 1048576
	InboundWebhookRatePerMin  = 120
	PublicPageMaxBytes        = 10 << 20
	PublicPageRatePerMin      = 60
	ContractCallMaxBytes      = 25 << 20
	// ProcessorReferenceMaxChars is the fixed processor.payment.v1 wire bound.
	ProcessorReferenceMaxChars = 200
	StaffBannerDefaultHeight   = 48
	// CalendarVideoMeetingIDMaxChars is the published calendar video provider meeting ID bound.
	CalendarVideoMeetingIDMaxChars = 200
	// FormsMaxRepeatingIndex is the highest accepted repeating-row index (0..N) in
	// pkg/modulekit/forms ParseFormAnswers (CORE-33); larger forged indices are ignored.
	FormsMaxRepeatingIndex     = 99
	ClientAccessDaysAfterClose = 14
	MailMatchListMax           = 50
	ArchiveZipPathMaxBytes     = 255
	ModuleDeviceUnusedDays     = 90
	TempPasswordBytes          = 18
	// FirstPasswordMax is the longest a staff grant may keep a client's choose-a-password link open.
	FirstPasswordMax = 60 * 24 * time.Hour
	// VisitorMailMax is how many emails one visit to a module's public page can send its visitor.
	VisitorMailMax = 3
)

// DocCategory is one default filing category.
type DocCategory struct {
	Meta
	Name        string `db:"name"`
	Description string `db:"description"`
	Tier        string `db:"tier"`
	Folder      string `db:"folder"`
	Active      bool   `db:"active"`
}

func (DocCategory) TableName() string { return "doc_categories" }

// DefaultDocCategories is the PRD category list. High-tier names match section 8.21.
func DefaultDocCategories() []DocCategory {
	return []DocCategory{
		{Name: "court_filing", Description: "Pleading, motion, petition, order, judgment, exhibit, or a party's notice of hearing", Tier: "high", Folder: "Pleadings", Active: true},
		{Name: "court_notice", Description: "Clerk or e-filing notice: filing confirmation, online case record page, hearing notice or link", Tier: "high", Folder: "Pleadings", Active: true},
		{Name: "discovery", Description: "Interrogatories, requests for production or admission, responses, depositions", Tier: "high", Folder: "Discovery", Active: true},
		{Name: "correspondence", Description: "Letter or email to or from the client, counsel or a third party, including plea offers", Tier: "standard", Folder: "Correspondence", Active: true},
		{Name: "agency_notice", Description: "Letter from a government agency, such as child support, IRS, DOR, Children's Division or MSPD", Tier: "high", Folder: "Correspondence", Active: true},
		{Name: "estate_planning", Description: "The will, trust, power of attorney, directive or beneficiary deed itself", Tier: "high", Folder: "Client documents", Active: true},
		{Name: "property_title", Description: "Deed, deed of trust, mortgage release, secured note, survey, title", Tier: "standard", Folder: "Client documents", Active: true},
		{Name: "financial_record", Description: "Bank or tax record, pay stub, statement, invoice, income and expense or asset and debt form", Tier: "standard", Folder: "Client documents", Active: true},
		{Name: "personal_record", Description: "ID, birth, death or dissolution certificate, driving record, completion certificate", Tier: "standard", Folder: "Client documents", Active: true},
		{Name: "medical_insurance", Description: "Medical record or evaluation, health or vision insurance document", Tier: "standard", Folder: "Client documents", Active: true},
		{Name: "contracts_agreements", Description: "Contract between parties, prenup, articles, bylaws or operating agreement", Tier: "high", Folder: "Client documents", Active: true},
		{Name: "police_criminal", Description: "Police report, probable cause statement, citation, bodycam report, restitution", Tier: "high", Folder: "Evidence", Active: true},
		{Name: "evidence_media", Description: "Photo, video, screenshot, text messages or call log, including phone message exports", Tier: "standard", Folder: "Evidence", Active: true},
		{Name: "call_meeting", Description: "Recording, transcript or notes of a phone call, voicemail or meeting", Tier: "standard", Folder: "Notes", Active: true},
		{Name: "engagement_intake", Description: "This firm's fee agreement, invoice, intake or consultation notes, MSPD forms", Tier: "standard", Folder: "Billing", Active: true},
		{Name: "firm_work_product", Description: "This firm's memo, research, hearing or trial prep, case notes", Tier: "standard", Folder: "Notes", Active: true},
		{Name: "reference", Description: "Article, statute, template, logo or blank form; not about a client matter", Tier: "standard", Folder: "Notes", Active: true},
	}
}

// DefaultPartyRoles is the matter-party role list from section 5.
func DefaultPartyRoles() []string {
	return []string{
		"client", "opposing party", "opposing counsel", "prosecutor", "judge", "expert",
		"witness", "co-counsel", "guardian ad litem", "referrer", "officer", "authorized user",
	}
}

// DefaultFolders is the per-practice-area folder list.
func DefaultFolders() []string {
	return []string{"Correspondence", "Pleadings", "Discovery", "Evidence", "Client documents", "Billing", "Notes"}
}

// DefaultMarkers is the core matter-marker list.
func DefaultMarkers() []string {
	return []string{"Pro bono", "Zero fee", "Also asked about"}
}

// DefaultRetrySchedule is the wait before each attempt of one Doc Tender unit: the
// first try at once, the second after 1 minute, the third after 10 minutes, and the
// last, on the fallback model, after 1 hour.
const DefaultRetrySchedule = `["0s","1m0s","10m0s","1h0m0s"]`

// PasuTaskNoticeKind is a native in-app-only workspace notification.
const PasuTaskNoticeKind = "pasu_task"

// DefaultNotificationPrefs is the firm channel grid: every kind in-app, and email for the named kinds.
// The trust-flag email cannot be turned off.
const DefaultNotificationPrefs = `{"email":["trust_flag","deadline_reminder","court_calendar","update_failure","module_alert","module_egress_denied"],"email_locked":["trust_flag"],"in_app":["trust_flag","deadline_reminder","court_calendar","replenishment","matter_assignment","pasu_task","update_failure","module_alert","module_egress_denied"]}`

// HighTierCategories are the categories that need two agreeing models.
func HighTierCategories() []string {
	return []string{
		"court_filing", "court_notice", "discovery", "agency_notice",
		"police_criminal", "estate_planning", "contracts_agreements",
	}
}

// LawPay PMS diagnostic field limits.
const (
	PaymentErrorCodeMaxChars    = 16
	PaymentErrorMessageMaxChars = 2000
	PaymentErrorContextMaxChars = 1000
	LawPayErrorCodeChars        = 10
	LawPayChargeStatusChars     = 8
)

// Module network protocol bounds and defaults.
const (
	ModuleNetworkMaxEntries  = 32
	ModuleNetworkDefaultPort = 443
	ModuleNetworkMaxPort     = 65535
	DNSLabelMaxBytes         = 63
	DNSNameMaxBytes          = 253
)

const ModuleHTTPPort = 80

// ModuleEgressProxyPort is the fixed container protocol used by core and supervisor.
const ModuleEgressProxyPort = moduleproxy.Port

// ModuleCallerRebuildInterval bounds Docker DNS rebuilds after a miss or failure.
// Cached identities are still checked on every request before policy is applied.
const ModuleCallerRebuildInterval = 5 * time.Second

// ModuleCoreAlias exists only on the modules Docker network, for listener binding.
const ModuleCoreAlias = moduleproxy.CoreAlias

// Mail protocol ports supported by setting-based module egress, not firm tunables.
const (
	ModuleSMTPPort           = 25
	ModuleSMTPSPort          = 465
	ModuleSMTPSubmissionPort = 587
	ModuleIMAPPort           = 143
	ModuleIMAPSPort          = 993
)

// Values of mail.smtp_security, how system mail is encrypted. MailSecurityAuto picks
// implicit TLS on ModuleSMTPSPort (465) and STARTTLS on any other port.
const (
	MailSecurityAuto        = "auto"
	MailSecuritySTARTTLS    = "starttls"
	MailSecurityImplicitTLS = "implicit_tls"
)

// ModuleDataDirMaxLen is the longest path a module may name as container.data_dir.
const ModuleDataDirMaxLen = 200

// Restore-file lock polling is an internal cancellation granularity, not a firm setting.
const RestoreFileLockPoll = 25 * time.Millisecond

// RestoreAuditRetryLimit bounds background retries of an incomplete audit replay.
const RestoreAuditRetryLimit = time.Minute

// RestoreAuditStartupLimit limits the first replay attempt before serving.
const RestoreAuditStartupLimit = 3 * time.Second

// RestoreReservationCleanupTimeout bounds best-effort cleanup during shutdown.
const RestoreReservationCleanupTimeout = 2 * time.Second

// SavedAnswerTTL limits how long a session's sensitive POST response is kept in
// memory. SavedAnswerBackTTL limits its body-free navigation tombstone. These
// are fixed security/lifecycle bounds, not firm-configurable retention policy.
const (
	SavedAnswerTTL     = 2 * time.Minute
	SavedAnswerBackTTL = time.Hour
	SavedAnswerEntries = 1024 // fixed upper bound on retained navigation and response records
)

// CarryoverRecheckLimit bounds database reads while Core is stopped for bring-back.
const CarryoverRecheckLimit = 15 * time.Second

// CarryoverStartupLimit bounds Core's wait for Supervisor recovery.
const CarryoverStartupLimit = time.Minute

// CarryoverWriteLimit bounds the write phase while Core is stopped.
const CarryoverWriteLimit = 2 * time.Minute

// CarryoverWriteLockLimit makes blocked database checks fail before the write deadline.
const CarryoverWriteLockLimit = 15 * time.Second

// ModuleSnapshotLock is the Postgres advisory lock shared by module decision writers
// and taken exclusively by the supervisor through backup snapshot export.
const ModuleSnapshotLock int64 = 6242911242958205267

// Bounds on a module manifest's layout_pages (PRD 8.6, module screens): how many pages
// a module declares, how many tabs and panels each page has, and how long an id or a
// title may be. ModuleLayoutPanelsMax stays under the panels one saved layout holds.
// Fixed manifest limits, not firm settings.
const (
	ModuleLayoutPagesMax  = 20
	ModuleLayoutTabsMax   = 12
	ModuleLayoutPanelsMax = 40
	ModuleLayoutIDMaxLen  = 32
	ModuleLayoutTitleMax  = 80
)

// Pasu inference protocol bounds, not firm preferences. Connection names leave
// room for a revision suffix in the sealed credential reference. The wire cap
// bounds provider-controlled replies before decoding, and credential length
// bounds what the core will place in an HTTP header.
const (
	PasuConnectionNameMaxBytes             = 96
	PasuInferenceReferenceMaxBytes         = 128
	PasuInferenceModelMaxBytes             = 256
	PasuInferenceCredentialMaxBytes        = 8192
	PasuInferenceReplyMaxBytes             = 8 << 20
	PasuInferenceCatalogMaxModels          = 4096
	PasuInferenceCatalogMaxPages           = 8
	PasuInferenceMaxEfforts                = 16
	PasuChatCursorMaxBytes                 = 4096
	PasuInferenceAuditGrace                = 5 * time.Second
	PasuEmptyRegistryRevision       uint64 = 1
)

// NotificationChannels represents firm defaults, including an explicit Pasu
// opt-out that old stored channel lists could not express.
type NotificationChannels struct {
	Email             []string `json:"email"`
	EmailLocked       []string `json:"email_locked"`
	InApp             []string `json:"in_app"`
	PasuInAppDisabled bool     `json:"pasu_in_app_disabled,omitempty"`
}

func ParseNotificationChannels(value string) NotificationChannels {
	var channels NotificationChannels
	if err := json.Unmarshal([]byte(value), &channels); err != nil {
		channels = NotificationChannels{}
		_ = json.Unmarshal([]byte(DefaultNotificationPrefs), &channels)
	}
	return channels
}

func (c NotificationChannels) InAppEnabled(kind string) bool {
	if kind == PasuTaskNoticeKind {
		return !c.PasuInAppDisabled
	}
	return slices.Contains(c.InApp, kind)
}

// Connections to outside services that Pasu looks things up in: protocol bounds, not firm
// preferences. An answer is cut to what fits beside a chat, and a price is PACER's own.
const (
	ConnectAnswerMaxBytes = 4 << 20
	ConnectWait           = 60 * time.Second
	ConnectHelloWait      = 20 * time.Second
	ConnectSignInWait     = 10 * time.Minute
	ConnectTokenEarly     = time.Minute
	ConnectPagesMax       = 20
	ConnectToolsMax       = 400
	ConnectNameChars      = 60
	ConnectIDChars        = 32
	ConnectAboutChars     = 500
	ConnectFieldChars     = 200
	ConnectToolChars      = 2500
	ConnectPromptChars    = 40000
	ConnectBackChars      = 12000
	ConnectSentChars      = 8000
	ConnectRounds         = 6
	ConnectAsksMax        = 4
	ConnectLogRows        = 300
	ConnectRefDepth       = 6
	PacerPageCents        = 12
	PacerWaivedCents      = 4000
	PacerCodeSeconds      = 30
	PacerCodeDigits       = 6
	QuarterMonths         = 3
)

// Pasu private learning review and retention bounds.
const (
	PasuLearningInterval  = 20
	PasuLessonHistory     = 5
	PasuLessonLimit       = 24
	PasuLessonChars       = 1200
	PasuCueLimit          = 64
	PasuReviewTokens      = 800
	PasuComplexWords      = 400
	PasuLearningSlotRetry = 250 * time.Millisecond
)

// The providers' own sign-in programs: how long a sign-in stays open, how long its result
// is kept for the page that asked, and how long a program may take to start, download or stop.
const (
	HarnessSignInLife     = 15 * time.Minute
	HarnessSignInKept     = 10 * time.Minute
	HarnessCodeWait       = 90 * time.Second
	HarnessPoll           = 2 * time.Second
	HarnessKeyWait        = 30 * time.Second
	HarnessIdle           = 10 * time.Minute
	HarnessStart          = 45 * time.Second
	HarnessStop           = 3 * time.Second
	HarnessDownload       = 15 * time.Minute
	HarnessMinCall        = 3 * time.Minute
	HarnessListTries      = 10
	HarnessListSteady     = 2
	HarnessBeginTries     = 3
	HarnessCharsPerToken  = 4
	HarnessFirstAccount   = 1
	HarnessListPause      = time.Second
	HarnessLocalIdleConns = 8
	HarnessFreeTries      = 25               // looks before a list of only free models counts as the account's own
	HarnessTokenMargin    = 20 * time.Minute // how long a token has to last for a recording to go with it
	SpeechMinCall         = 30 * time.Minute // how long one recording may take to send and transcribe
	SpeechReplyMaxBytes   = 64 << 20
	// HarnessCatalogAge is how long a signed-in account's model list is used before opening a
	// picker asks for it again. Asking starts the account's own program.
	HarnessCatalogAge = time.Hour
	// DatabaseIdleConns is how many free database connections the core keeps for the next
	// request, and DatabaseIdleTime how long. Go keeps only 2, so under load nearly every
	// request opened a new one, until the machine had no port left for another. Two cores
	// run during an update, and both have to fit in Postgres's 100 connections.
	DatabaseIdleConns = 16
	DatabaseIdleTime  = 5 * time.Minute
	// PickerRefreshWait is how long an opening model picker waits for current lists; asking
	// goes on for up to PickerRefreshLimit after that.
	PickerRefreshWait  = 800 * time.Millisecond
	PickerRefreshLimit = 2 * time.Minute
	// PickerListAge is how long a list is shown without asking its connection again.
	PickerListAge = time.Minute
	// PasuInferenceTryLimit is how long a test question may take.
	PasuInferenceTryLimit = time.Minute
)

// Pictures and videos that Pasu makes in a chat.
const (
	MakeMinCall         = 20 * time.Minute // how long one picture or video may take
	MakePoll            = 5 * time.Second
	MakeCleanUp         = 20 * time.Second
	MakeSave            = 2 * time.Minute // it was paid for, so saving it gets time
	MakeReplyMaxBytes   = 128 << 20
	MakeRedirects       = 3
	MakeVideoMinSeconds = 3
	MakeVideoMaxSeconds = 15
	MakeNameWords       = 6
	MakeNameMaxChars    = 60
)

// MakeShapes are the shapes that Google's models take, width to height, the usual one first.
func MakeShapes(video bool) []string {
	if video {
		return []string{"16:9", "9:16"}
	}
	return []string{"16:9", "4:3", "1:1", "9:16"}
}

// MakeVideoLengths are the lengths the chat offers, in seconds.
func MakeVideoLengths() []int { return []int{4, 6, 8, 10, 15} }

// MakePrice is what Google publishes for a model that makes pictures or videos, in cents
// per million tokens (https://ai.google.dev/gemini-api/docs/pricing, read Dec 29, 2026).
type MakePrice struct {
	Input, Text, Media float64
	// Tokens is what one picture takes at Size, or one second of video.
	Tokens int
	Size   string
}

var makePrices = map[string]MakePrice{
	"gemini-nano-banana-3":        {Input: 150, Text: 750, Media: 3000, Tokens: 1680, Size: "2K"},
	"gemini-nano-banana-2.1":      {Input: 150, Text: 750, Media: 3000, Tokens: 1680, Size: "2K"},
	"gemini-3.1-flash-image":      {Input: 50, Text: 300, Media: 6000, Tokens: 1680, Size: "2K"},
	"gemini-3.1-flash-lite-image": {Input: 25, Text: 150, Media: 3000, Tokens: 1120, Size: "1K"},
	"gemini-3-pro-image":          {Input: 200, Text: 1200, Media: 12000, Tokens: 1120, Size: "2K"},
	"gemini-omni-1.2-flash":       {Input: 150, Text: 900, Media: 1200, Tokens: 5792, Size: "720p"},
}

// MakePriceOf returns a model's published price; ok is false when it isn't known here.
func MakePriceOf(model string) (p MakePrice, ok bool) {
	p, ok = makePrices[model]
	return p, ok
}

// Cents is about what one picture costs, or one second of video.
func (p MakePrice) Cents() float64 { return float64(p.Tokens) * p.Media / 1e6 }

// The list of what was left from first-time setup: how many lines show before it folds, and
// how many lines and how long a name its record takes, far more than the list can hold, so
// the record stays small whatever is posted.
const (
	FirstSetupShown   = 6
	FirstSetupOffMax  = 200
	FirstSetupItemMax = 100
)

// Moving a firm in: how many files an export can hold, how large one list, one ZIP inside
// it and one piece of an upload can be, how long a name or an answer can be, how many lists
// the page names, how many questions the AI sees at once, how long a date with no end
// takes on the calendar, and how long clearing away the practice copy may take.
const (
	MoveFilesMax     = 50000
	MoveListBytes    = 200 << 20
	MoveUnzipBytes   = 2 << 30
	MovePieceBytes   = 8 << 20
	MoveNameMax      = 1000
	MoveFromMaxChars = 60
	MoveAnswerMax    = 2000
	MoveListsShown   = 40
	MoveHintsMax     = 20
	MoveEventLength  = time.Hour
	MoveClearLimit   = time.Minute
)
