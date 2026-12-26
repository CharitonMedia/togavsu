"""One PR-wide decision for the planner and the package selector."""
import os
import re
import subprocess

CRITICAL = (
    "internal/trust/", "internal/billing/", "internal/lawpay/", "internal/ledgerseal/",
    "internal/access/", "internal/identity/", "internal/fieldkey/", "internal/netpolicy/",
    "internal/db/", "internal/audit/", "internal/storage/", "internal/files/",
    "internal/bootstrap/", "internal/supervisor/", "internal/moduleproxy/",
    "internal/settings/", "internal/core/pasu_chat", "internal/core/portal",
    "internal/core/file_share", "internal/core/directory", "deploy/upgrade/",
    "scripts/ci/", ".github/workflows/", "go.mod", "go.sum",
)
SENSITIVE = re.compile(
    r"trust|migrat|backup|restore|permission|access|auth|privilege|role|session|"
    r"login|signin|password|passkey|totp|security|grant|rbac|authoriz|acl\b", re.I
)
# A policy change can live in a generic handler. Inspect added AND removed lines.
# HTML/ARIA role attributes are markup, not authorization checks. Strip them from
# HTML tag context before POLICY so spacing around "=" cannot hide a SQL/Go check.
POLICY = re.compile(
    rb"^[+-](?![+-]{2})(?:.*?)(?:RequireRole|HasRole|CheckAccess|Permission|"
    rb"Authorize|IsAdmin|IsClient|IsStaff|CanAccess|CurrentUser|access\.|identity\.|"
    rb"user_role|actor_role|role_id|\brole\b|GrantScope|trust\.|TrustAccount|"
    rb"Backup|Restore|Migrat|TwoPhaseReady)", re.I | re.M
)
_HTML_TAG = re.compile(rb"<[^>]*>")
_HTML_ROLE_ATTR = re.compile(
    rb"""(?i)(?<![A-Za-z0-9_:-])role\s*=\s*(?:"[^"]*"|'[^']*'|[^\s"'=<>`]+)"""
)
_ARIA_ROLES = (
    b"alert|alertdialog|application|article|banner|blockquote|button|caption|cell|"
    b"checkbox|code|columnheader|combobox|comment|complementary|contentinfo|"
    b"definition|deletion|dialog|directory|document|emphasis|feed|figure|form|"
    b"generic|grid|gridcell|group|heading|img|insertion|link|list|listbox|"
    b"listitem|log|main|mark|marquee|math|menu|menubar|menuitem|menuitemcheckbox|"
    b"menuitemradio|meter|navigation|none|note|option|paragraph|presentation|"
    b"progressbar|radio|radiogroup|region|row|rowgroup|rowheader|scrollbar|"
    b"search|searchbox|separator|slider|spinbutton|status|strong|subscript|"
    b"superscript|switch|tab|table|tablist|tabpanel|term|textbox|time|timer|"
    b"toolbar|tooltip|tree|treegrid|treeitem"
)
_HTML_ROLE_CONTINUATION = re.compile(
    rb"(?im)^([+-][ \t]*)role\s*=\s*(?:\"" + b"(?:" + _ARIA_ROLES + rb")\"|'(?:"
    + _ARIA_ROLES + rb")'|(?:" + _ARIA_ROLES + rb"))[ \t]*/?>?[ \t]*$"
)


def _strip_html_role_attrs(patch):
    def strip_tag(match):
        return _HTML_ROLE_ATTR.sub(b"", match.group(0))

    stripped = []
    for line in _HTML_TAG.sub(strip_tag, patch).splitlines(keepends=True):
        if b"<" in line:
            line = _HTML_ROLE_ATTR.sub(b"", line)
        stripped.append(_HTML_ROLE_CONTINUATION.sub(rb"\1", line))
    return b"".join(stripped)


def database_change(path):
    lowered = path.lower()
    return (
        path.endswith(".sql")
        or any(s in lowered for s in ("migrat", "backup", "restore"))
        or lowered.startswith(("internal/modules/schema", "internal/modules/twophase"))
    )


def recursive(paths):
    # Known trust, access, backup and sign-in repairs remain broad even for
    # generic handler names. Other PRs are classified by their files and diff.
    if re.fullmatch(r"refs/pull/(?:45[5-9]|46[0-2]|464|477)/merge", os.getenv("GITHUB_REF", "")):
        return True
    code = [p for p in paths if not p.endswith(".md")]
    if any(p.startswith(CRITICAL) or SENSITIVE.search(p) or database_change(p) for p in code):
        return True
    if not code:
        return False
    patch = subprocess.check_output([
        "git", "diff", "--no-ext-diff", "--no-textconv", "--no-renames", "-U0",
        "HEAD^1", "HEAD", "--", ".", ":(exclude)*.md",
    ])
    return bool(POLICY.search(_strip_html_role_attrs(patch)))
