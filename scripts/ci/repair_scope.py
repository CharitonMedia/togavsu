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
_ARIA_LIST = rb"(?:" + _ARIA_ROLES + rb")(?:[ \t]+(?:" + _ARIA_ROLES + rb"))*"
_ARIA_ROLE_ATTR = re.compile(
    rb'(?i)(?<![A-Za-z0-9_:-])role[ \t]*=[ \t]*(?:"' + _ARIA_LIST + rb'"|\''
    + _ARIA_LIST + rb'\'|' + _ARIA_LIST + rb'(?=[ \t/>]|$))'
)
# Real HTML opening tags only. SQL/Go comparisons such as "< 3" never match.
_HTML_OPEN_TAG = re.compile(rb"<[a-zA-Z][\w:-]*(?:\s+[^<>]*)?(?:>|$)")
_HTML_TEMPLATE_FILE = re.compile(rb"(?i)(?:\.(?:html?|tmpl|gohtml|tpl)$|(?:^|/)templates/)")
_SQL_OR_GO = re.compile(
    rb"(?i)(?:\b(?:where|select|insert|update|delete|from|join|and|or|into|values|set)\b"
    rb"|:=|==|!=|<=|>=|\{|\}|\b(?:func|if|return|package|import)\b)"
)
# Match a single attribute at a time. Never retry a shorter prefix of a
# name as another attribute when a later character is not markup.
_ATTR_NAME = re.compile(rb"[A-Za-z_:][\w:.-]*")
_ATTR_VALUE = re.compile(rb"""(?:"[^"]*"|'[^']*'|[^\s"'=<>`]+)""")
_SPACE = re.compile(rb"[ \t]*")


def _diff_new_path(header):
    path = header[4:].strip()
    if path.startswith(b'"') and path.endswith(b'"'):
        path = path[1:-1]
    if path.startswith(b"b/"):
        path = path[2:]
    return b"" if path == b"/dev/null" else path


def _html_attr_continuation(payload):
    if b"<" in payload or _SQL_OR_GO.search(payload):
        return False
    pos = _SPACE.match(payload).end()
    while True:
        name = _ATTR_NAME.match(payload, pos)
        if not name:
            return False
        end = name.end()
        pos = _SPACE.match(payload, end).end()
        if payload.startswith(b"=", pos):
            pos = _SPACE.match(payload, pos + 1).end()
            value = _ATTR_VALUE.match(payload, pos)
            if not value:
                return False
            end = value.end()
            pos = _SPACE.match(payload, end).end()
        if pos == len(payload):
            return True
        if payload[pos] in b"/>":
            return payload[pos:].rstrip(b" \t") in (b">", b"/>")
        if pos == end:  # Adjacent tokens without whitespace are ambiguous.
            return False


def _strip_html_role_attrs(patch):
    def strip_tag(match):
        return _ARIA_ROLE_ATTR.sub(b"", match.group(0))

    html_file = False
    stripped = []
    for line in patch.splitlines(keepends=True):
        raw = line.rstrip(b"\r\n")
        if raw.startswith((b"diff --git ", b"--- ")):
            html_file = False
            stripped.append(line)
            continue
        if raw.startswith(b"+++ "):
            html_file = bool(_HTML_TEMPLATE_FILE.search(_diff_new_path(raw)))
            stripped.append(line)
            continue
        # Preserve every line for POLICY. Only markup with a literal ARIA
        # attribute needs the HTML pass, including when the role is mixed case.
        if not _ARIA_ROLE_ATTR.search(line):
            stripped.append(line)
            continue
        tagged = _HTML_OPEN_TAG.sub(strip_tag, line)
        payload = tagged[1:] if tagged[:1] in (b"+", b"-") and not tagged.startswith((b"+++", b"---")) else tagged
        payload = payload.rstrip(b"\r\n")
        if html_file or _html_attr_continuation(payload):
            tagged = _ARIA_ROLE_ATTR.sub(b"", tagged)
        stripped.append(tagged)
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
