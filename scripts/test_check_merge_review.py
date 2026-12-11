import copy
import unittest

import functools
import check_merge_review
from check_merge_review import trusted_checkout

check = functools.partial(check_merge_review.check, verify_checkout=lambda main: None)

MAIN, HEAD = "a" * 40, "b" * 40


class FakeRemote:
    def __init__(self, labels=(), title="T", body="B", head=HEAD, main=MAIN, conclusion="success",
                 task="unassigned", verdict="pass"):
        self.pr = {"number": 7, "state": "open", "base": {"ref": "main", "sha": MAIN}, "head": {"sha": head},
                   "labels": [{"name": n} for n in labels], "title": title, "body": body}
        self.main = main
        self.conclusion = conclusion
        self.context = {"base": MAIN, "head": HEAD, "pr": 7, "task_id": task, "title": "T", "body": "B"}
        self.later = None
        self.rerun = None
        self.reads = 0
        self.check_reads = 0
        self.report = {"reviewed_base": MAIN, "reviewed_head": HEAD, "task_id": task, "verdict": verdict,
                       "findings": [] if verdict == "pass" else [{"priority": "P1"}], "summary": "ok"}

    def gh(self, path):
        if path == "pulls/7":
            self.reads += 1
            pr = copy.deepcopy(self.pr)
            if self.reads > 1 and self.later:
                self.later(pr)
            return pr
        if path == "branches/main":
            return {"commit": {"sha": self.main if self.reads < 2 or not self.later else self.later_main}}
        raise AssertionError(path)

    def checks(self, head):
        self.check_reads += 1
        check = {"id": 1, "details_url": "https://github.com/x/actions/runs/1/job/1", "status": "completed",
                 "conclusion": self.conclusion, "head_sha": head}
        if self.check_reads > 1 and self.rerun:
            self.rerun(check)
        return {"Codex checkpoint": check}

    def review(self, check):
        return copy.deepcopy(self.report), copy.deepcopy(self.context)


class MergeReviewTests(unittest.TestCase):
    def test_refuses_to_run_outside_a_clean_checkout_of_main(self):
        with self.assertRaises(ValueError):
            trusted_checkout("0" * 40)
        with self.assertRaises(ValueError):
            check_merge_review.check(FakeRemote(), 7)

    def test_passes_when_the_review_still_covers_the_pr(self):
        self.assertEqual(check(FakeRemote(), 7), ("unassigned", HEAD))
        self.assertEqual(check(FakeRemote(labels=["togavsu-task:control"], task="control"), 7), ("control", HEAD))

    def test_changes_while_the_review_is_checked_block_the_merge(self):
        changes = [lambda pr: pr["head"].update(sha="c" * 40),
                   lambda pr: pr["labels"].append({"name": "togavsu-task:core-1"}),
                   lambda pr: pr.update(title="Other"),
                   lambda pr: pr.update(body="Other"),
                   lambda pr: pr.update(state="closed"),
                   lambda pr: pr["base"].update(sha="c" * 40)]
        for change in changes:
            remote = FakeRemote()
            remote.later, remote.later_main = change, MAIN
            with self.assertRaises(ValueError):
                check(remote, 7)
        remote = FakeRemote()
        remote.later, remote.later_main = (lambda pr: None), "c" * 40
        with self.assertRaises(ValueError):
            check(remote, 7)

    def test_a_rerun_of_the_checkpoint_during_the_check_blocks_the_merge(self):
        reruns = [lambda c: c.update(id=2, details_url="https://github.com/x/actions/runs/1/job/2",
                                     status="queued", conclusion=None),
                  lambda c: c.update(id=2, details_url="https://github.com/x/actions/runs/1/job/2",
                                     conclusion="failure"),
                  lambda c: c.update(status="in_progress", conclusion=None),
                  lambda c: c.clear()]
        for rerun in reruns:
            remote = FakeRemote()
            remote.rerun = rerun
            with self.assertRaises(ValueError):
                check(remote, 7)

    def test_label_added_after_an_unassigned_pass_blocks_the_merge(self):
        with self.assertRaises(ValueError):
            check(FakeRemote(labels=["togavsu-task:core-1"]), 7)

    def test_renamed_or_removed_task_label_blocks_the_merge(self):
        with self.assertRaises(ValueError):
            check(FakeRemote(labels=["togavsu-task:core-2"], task="core-1"), 7)
        with self.assertRaises(ValueError):
            check(FakeRemote(task="core-1"), 7)

    def test_two_labels_or_the_reserved_name_block_the_merge(self):
        with self.assertRaises(ValueError):
            check(FakeRemote(labels=["togavsu-task:a", "togavsu-task:b"]), 7)
        with self.assertRaises(ValueError):
            check(FakeRemote(labels=["togavsu-task:unassigned"]), 7)

    def test_changed_title_description_head_or_main_blocks_the_merge(self):
        for remote in (FakeRemote(title="Other"), FakeRemote(body="Other"), FakeRemote(head="c" * 40),
                       FakeRemote(main="c" * 40)):
            with self.assertRaises(ValueError):
                check(remote, 7)

    def test_no_passing_checkpoint_blocks_the_merge(self):
        with self.assertRaises(ValueError):
            check(FakeRemote(conclusion="failure"), 7)
        with self.assertRaises(ValueError):
            check(FakeRemote(verdict="fail"), 7)


if __name__ == "__main__":
    unittest.main()
