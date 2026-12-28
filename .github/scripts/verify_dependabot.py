"""Authorize only verified Dependabot updates to the Go builder image.

An ineligible PR produces no outputs. API errors fail the read-only job.
The merge job never executes code from the proposed changes.
"""

import base64
import json
import os
import re
import subprocess
import sys
from pathlib import Path

# GitHub.com REST account ID for dependabot[bot], the expected PR and commit author.
dependabot_id = 49699333


def api(path, **fields):
    repo = os.environ["GITHUB_REPOSITORY"]
    args = ["gh", "api", "--method", "GET", f"repos/{repo}/{path}"]
    for key, value in fields.items():
        args.extend(["--raw-field", f"{key}={value}"])
    return json.loads(subprocess.check_output(args))


def skip(message):
    print(message)
    sys.exit(0)


def dockerfile_at(sha):
    return base64.b64decode(api("contents/Dockerfile", ref=sha)["content"])


def eligible_update(before, after):
    """Allow only an increasing same-major Go version in the current layout."""
    # The scratch runtime has no version to bump. Fail closed if either
    # stage changes or the trusted Dockerfile gains another FROM instruction.
    stages = re.findall(rb"(?im)^[ \t]*FROM[ \t]+([^\r\n]+)", before)
    if len(stages) != 2 or stages[1] != b"scratch":
        return False

    pattern = rb"(?m)^FROM golang:([0-9]+\.[0-9]+\.[0-9]+)-alpine AS builder\r?$"
    old = re.search(pattern, before)
    new = re.search(pattern, after)
    if not old or not new:
        return False

    # Splice just the version into the trusted bytes. This keeps whitespace,
    # image variants, stage names and every other instruction unchanged.
    if before[:old.start(1)] + new[1] + before[old.end(1):] != after:
        return False
    previous = tuple(map(int, old[1].split(b".")))
    proposed = tuple(map(int, new[1].split(b".")))
    return proposed[0] == previous[0] and proposed > previous


def main():
    """Verify the tested commit against the current target branch."""
    repo = os.environ["GITHUB_REPOSITORY"]
    owner, name = repo.split("/", 1)
    event = json.loads(Path(os.environ["GITHUB_EVENT_PATH"]).read_text())
    run = event["workflow_run"]

    # workflow_run matches by display name. Confirm the exact workflow file too.
    if run["path"] != ".github/workflows/docker-checks.yml":
        skip("Only the repository Docker test workflow can authorize a merge.")

    branch = run["head_branch"]
    head = run["head_sha"]
    # Dependabot uses this prefix for the docker ecosystem in dependabot.yml.
    # The PR and commit account checks below establish provenance.
    if not branch.startswith("dependabot/docker/"):
        skip("Only Docker base image updates are eligible.")

    # main is the only merge target. The publishing workflow also runs from main.
    candidates = api("pulls", state="open", head=f"{owner}:{branch}", base="main")
    if len(candidates) != 1:
        skip("The tested branch does not identify a single open PR into main.")

    pr = candidates[0]
    repo_id = event["repository"]["id"]
    if (pr["user"]["id"] != dependabot_id or pr["draft"]
        or pr["head"]["repo"]["id"] != repo_id
        or pr["base"]["repo"]["id"] != repo_id or pr["base"]["ref"] != "main"
        or pr["head"]["ref"] != branch or pr["head"]["sha"] != head):
        skip("The open PR does not match the Dependabot workflow run.")

    base = api("branches/main")["commit"]["sha"]
    # Compare fixed SHAs so a push during verification cannot change which
    # commits or files are checked. Collect every page, even for large PRs.
    pages = json.loads(subprocess.check_output([
        "gh", "api", "--method", "GET", "--paginate", "--slurp",
        f"repos/{repo}/compare/{base}...{head}", "--raw-field", "per_page=100",
    ]))
    comparison = pages[0]
    if (comparison["status"] != "ahead"
        or comparison["merge_base_commit"]["sha"] != base):
        skip("The tested PR commit is not based on the current main.")

    commits = [commit for page in pages for commit in page["commits"]]
    commit_shas = {commit["sha"] for commit in commits}
    if (len(commit_shas) != len(commits) or len(commits) != comparison["ahead_by"]
        or head not in commit_shas):
        skip("GitHub did not return the complete set of commits for the tested PR.")

    # GitHub returns the file list for the entire comparison on the first page.
    if [(item["filename"], item["status"]) for item in comparison["files"]] != [
        ("Dockerfile", "modified")
    ]:
        skip("Only changes to the existing Dockerfile are eligible.")

    # A valid signature can come from a contributor's key. Use GitHub's
    # documented signing-key flag to verify that GitHub signed each commit.
    signature_query = """
    query($owner: String!, $name: String!, $sha: GitObjectID!) {
      repository(owner: $owner, name: $name) {
        object(oid: $sha) {
          ... on Commit { signature { isValid wasSignedByGitHub } }
        }
      }
    }
    """
    for commit in commits:
        sha = commit["sha"]
        if (commit["author"] or {}).get("id") != dependabot_id:
            skip(f"Commit {sha} was not authored by Dependabot.")

        signing_result = json.loads(subprocess.check_output([
            "gh", "api", "graphql", "--raw-field", f"query={signature_query}",
            "--raw-field", f"owner={owner}", "--raw-field", f"name={name}",
            "--raw-field", f"sha={sha}",
        ]))
        signed_commit = signing_result["data"]["repository"]["object"] or {}
        signature = signed_commit.get("signature") or {}
        if not (signature.get("isValid") and signature.get("wasSignedByGitHub")):
            skip(f"Commit {sha} does not have a verified GitHub signature.")

    if not eligible_update(dockerfile_at(base), dockerfile_at(head)):
        skip("Only minor and patch upgrades of the Go builder are eligible.")

    # A successful run may contain skipped jobs. Require the explicit
    # aggregate from this exact attempt, including when jobs are paginated.
    checks_path = f"actions/runs/{run['id']}/attempts/{run['run_attempt']}/jobs"
    check_results = subprocess.check_output([
        "gh", "api", "--method", "GET", "--paginate",
        f"repos/{repo}/{checks_path}", "--raw-field", "per_page=100",
        "--jq", '.jobs[] | select(.name == "PR checks") | .conclusion',
    ], text=True).splitlines()
    if check_results != ["success"]:
        skip("The 'PR checks' job must pass.")

    with Path(os.environ["GITHUB_OUTPUT"]).open("a") as output:
        print(f"number={pr['number']}", f"head={head}", f"base={base}", sep="\n", file=output)


if __name__ == "__main__":
    main()
