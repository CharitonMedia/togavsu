"""Validate the recorded Word run against the DOCX it opened."""
import re
from pathlib import Path


WORD_ARTIFACT = "docs/release/evidence/AC-041-word.docx"
WORD_REPRODUCTION = "word-evidence"


def word_evidence_is_bound(operator, checks):
    return (isinstance(operator, dict) and operator.get("artifact") == WORD_ARTIFACT
            and operator.get("reproduced_by") == WORD_REPRODUCTION and WORD_REPRODUCTION in checks)


def word_review_passed(record, operator, size):
    filename = re.escape(Path(operator["artifact"]).name)
    sha256 = re.escape(operator["sha256"])
    try:
        contents = record.decode("utf-8").replace("\r\n", "\n")
    except UnicodeError:
        return False
    _, _, run = contents.partition("\n## The Word run\n")
    run, _, _ = run.partition("\n## ")
    return bool(re.search(
        rf"(?m)^file {filename} sha256 {sha256} bytes {size}\n"
        r"Word [^\n]+\n"
        r"alerts off: opened with no repair and no prompt:[^\n]+\n"
        r"alerts on: opened with no repair and no prompt:[^\n]+\n"
        r"PASS\n```\n\nExit code 0\.",
        run,
    ))
