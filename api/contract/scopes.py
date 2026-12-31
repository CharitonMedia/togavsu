"""Bearer scopes declared by the core contract.

A session is authorized by role. A bearer token must also hold every scope on the operation.
Dynamic view scopes use the pattern views:{module_id}.{view}:read and are granted per install.
"""

SCOPES = {
 "webhooks:authorization": "Receive the provider's Authorization header on inbound hooks that set forward_authorization. It never authenticates to the core.",
 "module_settings:write": "Save the calling module's own settings, with an admin viewer. Keys named by a host_setting network entry need a firm admin directly.",
    "profile:read": "Read the caller's profile and shell preferences.",
    "profile:write": "Update the caller's profile, password, and personal settings.",
    "sessions:read": "List sessions.",
    "sessions:write": "End a session.",
    "tokens:read": "List API token metadata.",
    "tokens:write": "Issue an API token (admin) or revoke one (owner or admin).",
    "users:read": "Read users.",
    "users:write": "Create or change users.",
    "contacts:read": "Read contacts and their channels.",
    "contacts:write": "Write contacts and their channels.",
    "matters:read": "Read matters, parties, and fee agreements.",
    "matters:write": "Write matters, parties, and fee agreements.",
    "markers:write": "Register, update, or revoke marker definitions in the calling module's own namespace.",
    "notes:read": "Read notes.",
    "notes:write": "Write notes.",
    "conflicts:read": "Read conflict records and checks.",
    "conflicts:write": "Write conflict records.",
    "conflicts:decide": "Record an attorney conflict decision.",
    "settings:read": "Read settings and admin lists.",
    "settings:write": "Change settings and admin lists.",
    "time:read": "Read time entries and timers.",
    "time:write": "Write time entries and timers.",
    "expenses:read": "Read expenses.",
    "expenses:write": "Write expenses.",
    "invoices:read": "Read invoices and invoice PDFs.",
    "invoices:write": "Draft, change, void, or write off invoices.",
    "invoices:approve": "Approve an invoice.",
    "invoices:send": "Send an invoice.",
    "payments:read": "Read payments.",
    "payments:write": "Record or reverse payments.",
    "trust:read": "Read trust accounts, the ledger, flags, and reconciliations.",
    "trust:write": "Post a trust deposit, or another trust write that isn't a withdrawal, if the role allows it.",
    "trust:withdraw": "Post a trust withdrawal, transfer, refund, adjustment, or reversal.",
    "reports:read": "Read billing reports.",
    "calendar:read": "Read calendar events and available dates.",
    "calendar:write": "Write calendar events and iCal feeds.",
    "deadlines:read": "Read deadlines.",
    "deadlines:write": "Write deadlines.",
    "pasu_tasks:read": "Read canonical Pasu tasks and comments the staff caller can see.",
    "pasu_tasks:write": "Create, update, assign or comment on a canonical Pasu task; link an authorized file version.",
    "pasu_inbox:read": "Read your Pasu inbox or, for an admin, a selected recipient’s inbox.",
    "pasu_inbox:write": "Send a Pasu handoff or accept a handoff addressed to the caller.",
    "pasu_assistant:read": "Read Pasu assistant plans, runs, checkpoints and a stage’s worker orientation.",
    "pasu_assistant:write": "Propose, edit or decide an assistant plan, start its run, execute a fenced stage attempt or review a stage.",
    "pasu_chat:read": "Read your Pasu chat conversations, an explicitly shared conversation, or, for an admin, shared conversations, and the approved Model·Effort picker options.",
    "pasu_chat:write": "Start, edit and send Pasu chat messages, share and file conversations, and cancel or retry replies.",
    "pasu_bots:read": "Read your personal assistants, published firm workers, bot runs, checkpoints, runtime footprint, authorized ICM documents, and approved BotStage picker options.",
    "pasu_bots:write": "Create, configure, and archive personal assistants, save per-user picker selections, submit/cancel/approve/resume bot runs, and write authorized ICM documents.",
    "pasu_projects:read": "Read firm-owned Pasu shared project workspaces, instructions, selected native source versions, shared messages, and linked canonical tasks.",
    "pasu_projects:write": "Create and update firm-owned Pasu shared project workspaces, instructions, entity groups, related-matter links, selected native source versions, shared messages, and linked canonical task handoffs.",
    "files:read": "Read file metadata, versions, and renditions.",
    "files:write": "Upload, rename, move, and trash files.",
    "files:share": "Get a short-lived link that serves one file's current version once, with no sign-in, to hand to an outside service.",
    "editor:run": "List editor commands and run or convert a file.",
    "doc_tender:read": "Read Doc Tender jobs, exceptions, categories, and naming.",
    "doc_tender:write": "Retry a job, resolve an exception, or edit categories and naming.",
    "search:use": "Use header search.",
    "notifications:read": "Read notifications and preferences.",
    "notifications:write": "Send a notification or mark one read.",
    "layouts:read": "Read layouts and widgets.",
    "layouts:write": "Save layouts.",
    "help:read": "Read help sections, items, and the guide.",
    "help:write": "Edit help, or register pages under the calling module's own heading.",
    "events:read": "Read the activity stream and a matter timeline.",
    "events:write": "Append a module event.",
    "audit:read": "Read the audit log.",
    "webhooks:read": "Read webhook delivery state.",
    "ai:use": "Ask the core to run a model. The provider key stays in the core.",
    "ai:admin": "Manage provider keys and read the AI call log.",
    "backups:admin": "Create, download, and restore backups.",
    "updates:admin": "Read update history and start an update.",
    "modules:read": "Read modules, marketplace listings, and domain handlers.",
    "modules:write": "Install, update, configure, and remove modules, and approve anything a module asks for, even access this token doesn't have.",
    "module_secrets:write": "Store and read the calling module's own sealed secrets.",
    "mail:send": "Send firm mail to Togavsu users and matter parties through system mail.",
    "mail:system": "Receive the core's system mail and deliver it through the firm's mail.",
    "users:directory": "Read the firm user directory: id, name, roles, and active. No email or sign-in fields.",
    "firm:read": "Read the firm profile: name, contact details, time zone, and client portal appearance.",
    "client_access:read": "Read whether a client contact has portal access and its status.",
    "client_access:write": "Grant, reset, deactivate, or reactivate client portal access for a client contact.",
    "books:read": (
        "Read the firm's invoices, payments, expenses, trust accounts, and trust ledger, "
        "and the billing details of billed contacts, firm-wide and without a viewer, "
        "for a module's background money work."
    ),
    "contracts:call": (
        "Call a core-brokered module service contract as a consumer "
        "(POST /api/v1/modules/contracts/{contract}/{operation}). Module tokens only."
    ),
    "contracts:provide": (
        "Provide a module service contract and push contract events to linked consumers. Module tokens only."
    ),
    "public_pages:serve": (
        "Serve public module pages, with no sign-in, at /p/{module_id}/. Module tokens only."
    ),
    "banner:show": (
        "Show a staff banner slot above firm pages. Module tokens only."
    ),
}

SCOPE_PATTERNS = [
    {
        "pattern": "views:{module_id}.{view}:read",
        "description": "Read one published module view through include= or the core API. An admin approves it at install.",
    }
]
