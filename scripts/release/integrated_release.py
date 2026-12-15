"""Require release source to include the reviewed integration and be on public main."""
import os
import re
import subprocess
import sys

from product_ci_evidence import REPO, github_api


def integrated_release(revision, checkout):
    try:
        pr = github_api(f"repos/{REPO}/pulls/60")
        main = github_api(f"repos/{REPO}/git/ref/heads/main")["object"]["sha"]
        merged = pr["merge_commit_sha"]
        if (pr["merged"] is not True or pr["base"]["ref"] != "main" or pr["base"]["repo"]["full_name"] != REPO
                or not all(re.fullmatch(r"[0-9a-f]{40}", sha or "") for sha in (merged, revision, main))):
            return False
        git_env = dict(os.environ, GIT_NO_REPLACE_OBJECTS="1")
        if subprocess.run(["git", "merge-base", "--is-ancestor", merged, revision],
                          cwd=checkout, env=git_env, capture_output=True).returncode:
            return False
        if subprocess.run(["git", "cat-file", "-e", f"{main}^{{commit}}"],
                          cwd=checkout, env=git_env, capture_output=True).returncode == 0:
            return subprocess.run(["git", "merge-base", "--is-ancestor", revision, main],
                                  cwd=checkout, env=git_env, capture_output=True).returncode == 0
        comparison = github_api(f"repos/{REPO}/compare/{revision}...{main}?per_page=1")
        return (comparison["status"] in ("ahead", "identical")
                and comparison["merge_base_commit"]["sha"] == revision)
    except (KeyError, OSError, TypeError, ValueError, subprocess.SubprocessError):
        return False


if __name__ == "__main__" and not integrated_release(sys.argv[1], os.getcwd()):
    raise SystemExit("Release certification requires a tag on public main that contains the merged release-final PR #60")
